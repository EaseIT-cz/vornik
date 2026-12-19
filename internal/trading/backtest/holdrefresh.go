package backtest

// The hold-and-refresh replay (GitHub #1169; trading-backtest-design.md,
// Amendment 2026-12-18, part C). It follows the live handler
// (placeapproved/hold_refresh.go) on daily bars, sizing every buy through
// the same trading.HoldRefreshBuy. Offline: a file in, a result out.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/trading"
	"vornik.io/vornik/internal/trading/rules"
)

// Refresh is one quarterly list: the targets the ranking rule
// (vornik_broker_ta.liquidity.build) picked before Session opened.
type Refresh struct {
	Session string   `json:"session"`
	Targets []string `json:"targets"`
	Members int      `json:"members"`
	Fetched int      `json:"fetched"`
	Missing []string `json:"missing"`
}

// BaselineHistory is the file vornik_broker_ta.baseline_history writes.
// Sessions are the benchmark's sessions, oldest first.
type BaselineHistory struct {
	Sessions   []string
	Bars       map[string]map[string]Bar
	Refreshes  []Refresh
	MembersSHA string
	Exclude    []string
}

// LoadBaseline reads a baseline history file.
func LoadBaseline(r io.Reader) (*BaselineHistory, error) {
	h := &BaselineHistory{Bars: map[string]map[string]Bar{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for n := 1; sc.Scan(); n++ {
		var l struct {
			Kind       string   `json:"kind"`
			Session    string   `json:"session"`
			Symbol     string   `json:"symbol"`
			Open       float64  `json:"open"`
			High       float64  `json:"high"`
			Low        float64  `json:"low"`
			Close      float64  `json:"close"`
			MembersSHA string   `json:"members_sha256"`
			Exclude    []string `json:"exclude"`
		}
		raw := sc.Bytes()
		if err := json.Unmarshal(raw, &l); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		switch l.Kind {
		case "meta":
			h.MembersSHA, h.Exclude = l.MembersSHA, l.Exclude
		case "refresh":
			var rf Refresh
			if err := json.Unmarshal(raw, &rf); err != nil {
				return nil, fmt.Errorf("line %d: %w", n, err)
			}
			h.Refreshes = append(h.Refreshes, rf)
		case "bar":
			if h.Bars[l.Session] == nil {
				h.Bars[l.Session] = map[string]Bar{}
			}
			h.Bars[l.Session][l.Symbol] = Bar{Open: l.Open, High: l.High, Low: l.Low, Close: l.Close}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for s, bars := range h.Bars {
		if _, ok := bars["SPY"]; ok {
			h.Sessions = append(h.Sessions, s)
		}
	}
	sort.Strings(h.Sessions)
	sort.Slice(h.Refreshes, func(i, j int) bool { return h.Refreshes[i].Session < h.Refreshes[j].Session })
	if len(h.Sessions) == 0 || len(h.Refreshes) == 0 {
		return nil, errors.New("baseline history: no SPY sessions or no refresh lines")
	}
	return h, nil
}

// HoldResult is one replay of the baseline.
type HoldResult struct {
	Positions         []Position
	RealisedBySession map[string]float64
	EquityBySession   map[string]float64 // cash plus holdings at each close
	SlotTooSmall      int                // buys skipped because one share cost more than the slot
}

// RunHoldRefresh replays cfg over h. Each refresh line replaces cfg's
// targets and refreshed date; slots, capital, stop and filler come from
// cfg. costMult scales the trader replay's costs (cost()).
func RunHoldRefresh(h *BaselineHistory, cfg trading.HoldRefresh, costMult float64) (HoldResult, error) {
	res := HoldResult{RealisedBySession: map[string]float64{}, EquityBySession: map[string]float64{}}
	if h.Refreshes[0].Session > h.Sessions[0] {
		return res, fmt.Errorf("baseline history: no refresh on or before the first session %s", h.Sessions[0])
	}
	s := &holdSim{
		cfg: cfg, costMult: costMult, res: &res,
		pol:    rules.DefaultPolicy(), // the cost model's half-spread, as the trader replay's
		filler: strings.ToUpper(strings.TrimSpace(cfg.Filler)),
		cash:   cfg.CapitalUSD, held: map[string]*Position{}, lastClose: map[string]float64{},
	}
	ri := -1
	for _, day := range h.Sessions {
		prev := ri
		for ri+1 < len(h.Refreshes) && h.Refreshes[ri+1].Session <= day {
			ri++
		}
		if ri != prev {
			s.bought = map[string]bool{}
		}
		s.session(day, h.Bars[day], h.Refreshes[ri])
	}
	for _, pos := range s.all {
		res.Positions = append(res.Positions, *pos)
	}
	return res, nil
}

// holdSim is one replay's state.
type holdSim struct {
	cfg       trading.HoldRefresh
	costMult  float64
	pol       rules.Policy
	filler    string
	res       *HoldResult
	cash      float64
	held      map[string]*Position
	lastClose map[string]float64
	all       []*Position
	bought    map[string]bool // symbols bought since the current refresh
	day       string
	bars      map[string]Bar
}

// session runs one session in the order live sees it.
func (s *holdSim) session(day string, bars map[string]Bar, refresh Refresh) {
	s.day, s.bars = day, bars
	// At the open: a gap through the stop. It runs before the refresh
	// sells, as a live broker stop fills at the open before the hourly run;
	// both price at the open, so the order changes only the recorded reason.
	s.exitWhere("stop_gap", func(b Bar, p *Position) (float64, bool) { return b.Open, b.Open <= p.Stop })
	// Every session, as live runs it each tick: sell what the current list
	// no longer keeps. Between refreshes the list does not change, so this
	// sells only a symbol that had no bar on its refresh session.
	empty := s.cfg.Slots - len(refresh.Targets)
	keep := map[string]bool{}
	for _, sym := range refresh.Targets {
		keep[sym] = true
	}
	if empty > 0 {
		keep[s.filler] = true
	}
	s.exitWhere("refresh", func(b Bar, p *Position) (float64, bool) { return b.Open, !keep[p.Symbol] })
	// Every session: the buy step, as live runs it each tick.
	if fresh(refresh.Session, day) {
		for _, sym := range refresh.Targets {
			s.buy(sym, s.cfg.SlotUSD())
		}
		if empty > 0 {
			s.buy(s.filler, s.cfg.SlotUSD()*float64(empty))
		}
	}
	// Intraday: the stop.
	s.exitWhere("stop", func(b Bar, p *Position) (float64, bool) { return p.Stop, b.Low <= p.Stop })
	s.mark()
}

// exitWhere sells, at the price hit returns, each holding with a bar today
// for which hit reports true.
func (s *holdSim) exitWhere(reason string, hit func(Bar, *Position) (float64, bool)) {
	for _, sym := range sortedKeys(s.held) {
		bar, ok := s.bars[sym]
		if !ok {
			continue
		}
		pos := s.held[sym]
		price, sell := hit(bar, pos)
		if !sell {
			continue
		}
		pos.Exit, pos.ExitSession, pos.Reason = price, s.day, reason
		pos.CostUSD = s.costMult * (cost(pos.Qty, pos.Entry, s.pol) + cost(pos.Qty, price, s.pol))
		pos.PnLUSD = pos.Qty*(price-pos.Entry) - pos.CostUSD
		pos.R = pos.PnLUSD / pos.risk()
		s.cash += pos.Qty*price - s.costMult*cost(pos.Qty, price, s.pol)
		s.res.RealisedBySession[s.day] += pos.PnLUSD
		delete(s.held, sym)
	}
}

// buy buys usd of sym at the open, sized and stopped as the live handler
// does, unless it is held, was bought since the refresh, or has no bar.
func (s *holdSim) buy(sym string, usd float64) {
	bar, ok := s.bars[sym]
	if !ok || s.held[sym] != nil || s.bought[sym] {
		return
	}
	_, qty, stop := trading.HoldRefreshBuy(usd, bar.Open, s.cfg.StopPct)
	if qty < 1 {
		s.res.SlotTooSmall++
		return
	}
	pos := &Position{Symbol: sym, EntrySession: s.day, Entry: bar.Open, InitialStop: stop, Stop: stop, Qty: qty, Side: "long"}
	s.cash -= qty*bar.Open + s.costMult*cost(qty, bar.Open, s.pol)
	s.held[sym], s.bought[sym] = pos, true
	s.all = append(s.all, pos)
}

// mark values cash plus holdings at the close; a symbol with no bar today
// keeps its last close.
func (s *holdSim) mark() {
	equity := s.cash
	for sym, pos := range s.held {
		if bar, ok := s.bars[sym]; ok {
			s.lastClose[sym] = bar.Close
		}
		px, ok := s.lastClose[sym]
		if !ok {
			px = pos.Entry
		}
		equity += pos.Qty * px
	}
	s.res.EquityBySession[s.day] = equity
}

// fresh reports whether a list refreshed on refreshed may still be bought
// from on day: the live handler's trading.HoldRefreshMaxAge.
func fresh(refreshed, day string) bool {
	r, err1 := time.Parse("2006-01-02", refreshed)
	d, err2 := time.Parse("2006-01-02", day)
	return err1 == nil && err2 == nil && d.Sub(r) <= trading.HoldRefreshMaxAge
}
