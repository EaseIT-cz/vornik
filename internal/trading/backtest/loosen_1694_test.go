package backtest

// GitHub #1694 (trading-backtest-design.md, Amendment 2026-12-30).

import (
	"bytes"
	"strings"
	"testing"

	"vornik.io/vornik/internal/trading/rules"
)

func loosenInput() LoosenInput {
	return LoosenInput{Policy: rules.DefaultPolicy(), Caps: Caps(), Sleeve: []string{"AAPL"},
		Recent: fixture(), Early: fixture(), WindowFrom: sessions[4]}
}

// Each setting admits an entry that the live rule refuses for that one reason.
func TestEachLooserSettingAdmitsWhatLiveRefuses_1694(t *testing.T) {
	score := func(edit func(*rules.Scorecard)) func(*History) {
		return func(h *History) {
			for _, s := range sessions {
				sc := good()
				edit(&sc)
				h.Scores[s]["AAPL"] = sc
			}
		}
	}
	for name, edit := range map[string]func(*History){
		"no_buffer":  score(func(sc *rules.Scorecard) { sc.SMA50 = 99.8 }),
		"total_2":    score(func(sc *rules.Scorecard) { sc.Total = 2 }),
		"no_rsi_top": score(func(sc *rules.Scorecard) { sc.RSI14 = 80 }),
		"no_spy_dip": func(h *History) {
			// Falls 2% every three sessions and stays above its averages; the
			// first three sessions have no return, so they must not trade.
			for i, s := range sessions {
				spy := good()
				spy.LastClose = 200 * (1 - 0.01*float64(i))
				h.Scores[s]["SPY"] = spy
				if i < 3 {
					delete(h.Scores[s], "AAPL")
				}
			}
		},
	} {
		in := loosenInput()
		edit(in.Recent)
		for _, l := range loosenings() {
			if l.name != "live" && l.name != name && l.name != "bold" {
				continue
			}
			got := len(runLoosening(in.Recent, in, l).one)
			if want := l.name != "live" && (l.name == name || name != "total_2"); (got > 0) != want {
				t.Errorf("%s case, %s: %d entries, want some: %v", name, l.name, got, want)
			}
		}
	}
}

func TestBiggerBuysMoreAndOnlyWiderSeesOtherSymbols_1694(t *testing.T) {
	in := loosenInput()
	for _, s := range sessions {
		in.Recent.Bars[s]["NVDA"] = in.Recent.Bars[s]["AAPL"]
		in.Recent.Scores[s]["NVDA"] = good()
	}
	in.Recent.Regions["NVDA"] = "us"
	runs := map[string]loosenRun{}
	for _, l := range loosenings() {
		runs[l.name] = runLoosening(in.Recent, in, l)
	}
	if live, big := runs["live"].one[0].Qty, runs["bigger"].one[0].Qty; live != 19 || big != 24 {
		t.Fatalf("shares %v and %v, want 19 ($2,000) and 24 ($2,500)", live, big)
	}
	for name, r := range runs {
		nvda := false
		for _, p := range r.one {
			nvda = nvda || p.Symbol == "NVDA"
		}
		if nvda != (name == "wider") {
			t.Errorf("%s: trades NVDA = %v", name, nvda)
		}
	}
}

// Each of the five conditions, failed alone, denies the pass.
func TestLoosenConditions_1694(t *testing.T) {
	trades := func(n int, sym string) (out []Position) {
		for range n {
			out = append(out, Position{Symbol: sym, EntrySession: sessions[len(out)], Qty: 1})
		}
		return out
	}
	base := func() map[string]map[string]loosenRun {
		runs := map[string]map[string]loosenRun{}
		for _, p := range loosenPeriods {
			runs[p] = map[string]loosenRun{
				"live": {one: trades(5, "AAPL"), pnl1: 100, pnl2: 80, drop: 50, trimmed: 20},
				"v":    {one: trades(5, "JPM"), pnl1: 150, pnl2: 120, drop: 60, trimmed: 30},
			}
		}
		return runs
	}
	if got := loosenConditions(base(), "v"); got != [5]bool{true, true, true, true, true} {
		t.Fatalf("better on every count: %v", got)
	}
	for i, tc := range []struct {
		period string
		edit   func(*loosenRun)
	}{
		{"window", func(r *loosenRun) { r.pnl1 = 100 }},
		{"early", func(r *loosenRun) { r.pnl2 = 80 }},
		{"window", func(r *loosenRun) { r.drop = 76 }},
		{"recent", func(r *loosenRun) { r.trimmed = 20 }},
		{"window", func(r *loosenRun) { r.one = append(trades(4, "JPM"), trades(5, "AAPL")...) }},
	} {
		runs := base()
		v := runs[tc.period]["v"]
		tc.edit(&v)
		runs[tc.period]["v"] = v
		want := [5]bool{true, true, true, true, true}
		want[i] = false
		if got := loosenConditions(runs, "v"); got != want {
			t.Errorf("condition %d: %v, want %v", i+1, got, want)
		}
	}
}

func TestLoosenReport_1694(t *testing.T) {
	var b bytes.Buffer
	if err := LoosenReport(&b, loosenInput()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## window: " + sessions[4], "## early", "| wider | ", "`wider` cannot pass", "Not modelled"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the report lacks %q", want)
		}
	}
	in := loosenInput()
	in.WindowFrom = "2030-01-01"
	if LoosenReport(&b, in) == nil {
		t.Error("a window after the history was accepted")
	}
	in = loosenInput()
	in.Sleeve = []string{"AAPL", "JPM"}
	if LoosenReport(&b, in) == nil {
		t.Error("a history without a traded symbol was accepted")
	}
}
