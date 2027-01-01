package ui

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/approval"
	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/textutil"
)

// The missions page (GitHub #1295; 2026-12-23-missions-design.md, 10.18). It
// reads and acts through the service REST uses. Everything a mission, a task or
// a judge wrote is shown as text; the only outside address that becomes a link
// is the draft pull request the daemon itself opened. A stored artifact id of
// one of the mission's own tasks becomes a link to that file (GitHub #1369).

const (
	missionDoneShown      = 50
	missionLinksShown     = 50 // different file ids looked up for one page
	missionMessagesShown  = 50
	missionDecisionsShown = 20
	missionTextShown      = 4_000
	missionReportsOpen    = 3
	maxMissionForm        = 64 << 10
)

// missionsService is what the page needs from *missions.Service.
type missionsService interface {
	Overview(ctx context.Context) ([]missions.Summary, int, error)
	Show(ctx context.Context, projectID, id string) (*missions.Detail, error)
	Usage(ctx context.Context, id string) ([]persistence.MissionUsage, error)
	Waiting(ctx context.Context) ([]*persistence.Mission, error)
	Act(ctx context.Context, projectID, id string, a missions.Action) (missions.Outcome, error)
	FailedJobs(ctx context.Context, tasks []*persistence.Task) map[string]missions.FailedJob
	Starters(projectID string) (missions.StarterList, error)
	FillStarter(projectID, id, workflow string, answers map[string]string) (missions.StarterCharter, error)
	Start(ctx context.Context, p missions.StartParams) (*persistence.Mission, error)
}

// WithMissions wires the missions page. Without it the page says how to turn
// missions on.
func WithMissions(m missionsService) ServerOption {
	return func(s *Server) { s.missions = m }
}

// missionState is a mission's status in plain words.
type missionState struct {
	Label  string
	Pill   string // the pill's colour class; the label carries the meaning
	Detail string
	Waits  bool // for the operator
}

func missionStateOf(m *persistence.Mission, answered bool, openTasks int, tokensToday int64, now time.Time) missionState {
	state := m.State(now)
	switch state.Kind {
	case persistence.MissionStateStopped:
		return missionState{Label: "Stopped", Pill: "pill-neutral"}
	case persistence.MissionStatePaused:
		return missionState{Label: "Paused", Pill: "pill-neutral", Detail: "It does nothing until you resume it. Its open jobs run on."}
	case persistence.MissionStateAsks:
		if answered {
			return missionState{Label: "Got your answer", Pill: "pill-info", Detail: "It goes on within seconds."}
		}
		return missionState{Label: "Waiting for you", Pill: "pill-warn", Waits: true}
	}
	tasks := ""
	if openTasks == 1 {
		tasks = "1 job in flight"
	} else if openTasks > 1 {
		tasks = fmt.Sprintf("%d jobs in flight", openTasks)
	}
	switch {
	case state.Kind == persistence.MissionStateFailing:
		what, next, _ := strings.Cut(state.Failing, ". ")
		if tasks != "" {
			next += " " + tasks + "."
		}
		return missionState{Label: what, Pill: "pill-warn", Detail: next}
	case state.Kind == persistence.MissionStateThinks:
		return missionState{Label: "Thinking", Pill: "pill-info", Detail: tasks}
	case state.Kind == persistence.MissionStateLimit && tokensToday >= m.DailyTokenLimit:
		return missionState{Label: "Asleep: today's tokens are used up", Pill: "pill-neutral", Detail: "It goes on at " + persistence.MissionClock(*state.Until) + ", or when you raise the limit."}
	case state.Kind == persistence.MissionStateLimit:
		return missionState{Label: "Asleep at a limit", Pill: "pill-neutral", Detail: "It looks again at " + persistence.MissionClock(*state.Until) + "."}
	case openTasks > 0:
		return missionState{Label: "Working", Pill: "pill-info", Detail: tasks}
	case state.Kind == persistence.MissionStateSleeps:
		return missionState{Label: "Asleep", Pill: "pill-neutral", Detail: "It looks again at " + persistence.MissionClock(*state.Until) + "."}
	default:
		return missionState{Label: "About to start its next turn", Pill: "pill-info"}
	}
}

// missionCost adds up a mission's usage rows.
func missionCost(rows []persistence.MissionUsage) (cost, notional float64) {
	for _, u := range rows {
		cost += u.BilledUSD + u.NotionalUSD
		notional += u.NotionalUSD
	}
	return cost, notional
}

// missionGoal is the charter's first line; the page shows the whole charter.
func missionGoal(charter string) string {
	goal, _, _ := strings.Cut(strings.TrimSpace(charter), "\n")
	return goal
}

// missionRow is one mission of the list.
type missionRow struct {
	ProjectID, Href, Goal, Question string
	State                           missionState
	TokensToday, Limit              int64
	Cost, Notional                  float64 // Notional: the part on self-hosted models, which nobody bills
	Stopped, Paused                 bool
	Muted                           bool   // none of its messages is sent
	ID, Again                       string // Again opens the start form with an ended mission's text
	Waits                           int    // questions and held jobs
}

// MissionsData backs missions.html.
type MissionsData struct {
	Title, CurrentPage string
	Did, Error         string // what an action of a row did
	// Off: missions do not run on this daemon.
	Off                    bool
	Waiting, Live, Stopped []missionRow
	More                   int
}

// MissionData backs mission.html.
type MissionData struct {
	Title, CurrentPage string
	Goal               string // the charter's first line
	M                  *persistence.Mission
	Base               string // the page's own address; actions are below it
	State              missionState
	Ended              bool
	Tab                string // work, talk or rules: the part a phone shows, and rules opens the settings
	// Question is the open question. Warning is what stood before it when it may
	// repeat text from outside.
	Question, Warning string
	Ask               missions.Question // Question in its parts
	Seen, Asked       string            // Seen is what the open page showed; when Asked differs, MovedOn is set
	QuestionMark      string            // names what an answer is for; "-" when nothing was asked
	MovedOn           bool
	Notice            string // a last word to the operator that asks nothing

	Next, Working, Held, Done []missionJob
	Filters                   []missionFilter
	DoneMore                  bool
	TokensToday               int64
	Cost, Notional            float64 // Notional: the part on self-hosted models, which nobody bills
	Money                     *missionMoneyView
	Elsewhere                 *missionElsewhere
	Picker                    []missionRow // the other missions, those that wait first

	Decision     *missionDecision // the held job that is open
	Watch        *missionJob
	Decisions    []persistence.WriteDecision
	Sources      []api.MissionSourceJSON
	Messages     []missionMessageRow
	MessageCount int
	Unread       []missionMessageRow // what the operator wrote and it has not read yet (#1596)
	// Reports are the newest, OldReports those behind them. Unreached: no
	// channel brings them.
	Reports, OldReports []persistence.MissionReport
	Unreached           bool
	ReportWarning       string
	Switches            missionSwitches

	Rules     *missionRules
	RulesNote string // why the rules cannot be changed here
	Again     string // opens the start form with an ended mission's text
	SentTo    string // where the project's messages go
	Models    []MissionModel
	PickModel missionPick
	PickJudge missionPick
	Confirm   *missionConfirm

	Did, Error string // what the last action did, or why it was refused
	// The drafts keep what the operator typed when an action is refused.
	Answer         string
	Charter, Model string
	TokensM        string // the daily token limit in millions
	EditOpen       bool
	Fingerprint    string
}

// missionMoneyView is what the project spent against its limits.
type missionMoneyView struct{ Today, Month, DailyLimit, MonthlyLimit float64 }

// missionElsewhere is what waits for the operator in other missions.
type missionElsewhere struct {
	N          int
	Href, Goal string
}

// missionSegment is one run of displayed conversation text: plain text, or
// a link to a stored artifact of the mission's own tasks (GitHub #1369).
type missionSegment struct {
	Text, Href string // Href is set only for a link; Text is shown, escaped.
}

type missionMessageRow struct {
	Seq        int64
	Mine       bool // the operator wrote it
	Folded     bool // a tool's answer
	Who        string
	Parts      []missionSegment // Text, segmented
	Asked      string           // what it asked the operator here
	AskedParts []missionSegment
	Reported   [][]missionSegment // what it told the operator here, segmented
	Calls      []string           // the other tools it used
	At         time.Time
	rawText    string // unsegmented, before artifact linking
	rawAsked   string
	rawReport  []string
}

// doneSaid and what the mission does: a message that is not read within seconds.
const doneSaid = "say-"

// missionsDone says what an action did, after the redirect.
var missionsDone = map[string]string{
	"started": "Started. Its first turn runs within seconds.",
	"say":     "Sent. The mission reads it within seconds.", "pause": "Paused.", "resume": "Resumed.",
	"muted": "Muted: it sends you nothing. Its questions stand here.", "unmuted": "It messages you again when it needs you.",
	"stop": "Stopped, for good.", "edit": "Saved. The next turn runs under it.",
	"stop-open":        "The mission is stopped. Some of its jobs could not be cancelled yet; the daemon tries again every 10 seconds.",
	"same":             "Nothing changed: it was so already.",
	"rules":            "Saved. The rule holds now.",
	"rules-later":      "Saved, but not in force yet: the daemon loads the project's file when no job runs.",
	"rules-failed":     "Saved in the project's file, but the daemon could not load it. The old rules hold until it can; the daemon's log says why.",
	"rules-unrecorded": "Saved. The change could not be written to the admin record; the daemon's log says why.",
}

// Missions serves /missions, /missions/new, /missions/{project}/{id} and the actions below it.
func (s *Server) Missions(w http.ResponseWriter, r *http.Request) {
	if refused := api.MissionAccess(r, s.isAdminKeyForSurface); refused != 0 {
		http.Error(w, strings.ToLower(http.StatusText(refused)), refused)
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/missions"), "/")
	post := r.Method == http.MethodPost
	if post {
		if err := approval.CheckRequest(r); err != nil {
			approval.WriteError(w, r, err)
			return
		}
	} else if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.missions == nil {
		if post {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		s.render(w, "missions.html", MissionsData{Title: "Missions", CurrentPage: "missions", Off: true})
		return
	}
	parts := strings.Split(rest, "/")
	switch {
	case rest == "" && !post:
		s.missionList(w, r)
	case rest == "new":
		s.missionNew(w, r)
	case len(parts) == 2 && !post:
		s.missionPage(w, r, parts[0], parts[1], http.StatusOK, doneData(r.URL.Query().Get("done")))
	case len(parts) == 3 && post:
		s.missionAct(w, r, parts[0], parts[1], parts[2])
	case len(parts) == 5 && parts[2] == "jobs" && post:
		if missionForm(w, r) {
			s.missionJobAct(w, r, parts[0], parts[1], parts[3], parts[4])
		}
	case len(parts) == 5 && parts[2] == "jobs":
		s.missionJobPart(w, r, parts[0], parts[1], parts[3], parts[4])
	case len(parts) == 3: // a refused action re-renders at its own address; reloading that is a GET
		http.Redirect(w, r, missionHref(parts[0], parts[1]), http.StatusSeeOther)
	default:
		http.NotFound(w, r)
	}
}

// doneData says what the last action did.
func doneData(code string) MissionData {
	if n, ok := jobNotices[code]; ok {
		if n.Bad {
			return MissionData{Error: n.Text}
		}
		return MissionData{Did: n.Text}
	}
	if code == doneSwitches {
		return MissionData{} // said beside the switches
	}
	if kind, ok := strings.CutPrefix(code, doneSaid); ok {
		if text := missions.SaidNotes[persistence.MissionStateKind(kind)]; text != "" {
			return MissionData{Did: "Sent. " + text}
		}
	}
	if text, ok := missionsDone[code]; ok || code == "" {
		return MissionData{Did: text}
	}
	return MissionData{Error: "Not done. Look at the job, and try again."}
}

// missionForm reads the form of an action; false after it has answered.
func missionForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxMissionForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "the form could not be read, or is too long", http.StatusBadRequest)
		return false
	}
	return true
}

func missionHref(projectID, id string) string {
	return "/ui/missions/" + url.PathEscape(projectID) + "/" + url.PathEscape(id)
}

// missionAgainHref opens the start form with a mission's instructions, model and
// limit in it.
func missionAgainHref(m *persistence.Mission) string {
	return "/ui/missions/new?" + url.Values{"project": {m.ProjectID}, "like": {m.ID}}.Encode()
}

func (s *Server) missionFailed(w http.ResponseWriter, err error) {
	if clientGone(err) {
		s.logger.Debug().Err(err).Msg("ui: the browser left the missions page")
		return
	}
	status, _, message := api.MissionRefusal(err)
	if status == http.StatusInternalServerError {
		s.logger.Error().Err(err).Msg("ui: the missions page failed")
	}
	http.Error(w, message, status)
}

func missionRowOf(m missions.Summary, now time.Time) missionRow {
	row := missionRow{ProjectID: m.Mission.ProjectID, Href: missionHref(m.Mission.ProjectID, m.Mission.ID), Goal: missionGoal(m.Mission.Charter),
		State: missionStateOf(m.Mission, m.Answered, m.OpenTasks, m.TokensToday, now), ID: m.Mission.ID, Paused: m.Mission.Status == persistence.MissionPaused, Muted: silent(m.Mission), TokensToday: m.TokensToday, Limit: m.Mission.DailyTokenLimit}
	row.Cost, row.Notional = missionCost(m.Usage)
	return row
}

func (s *Server) missionList(w http.ResponseWriter, r *http.Request) {
	rows, more, err := s.missions.Overview(r.Context())
	if err != nil {
		s.missionFailed(w, err)
		return
	}
	done := doneData(r.URL.Query().Get("done"))
	data := MissionsData{Title: "Missions", CurrentPage: "missions", More: more, Did: done.Did, Error: done.Error}
	now := time.Now()
	for _, m := range rows {
		row := missionRowOf(m, now)
		switch {
		case row.State.Waits:
			row.Question = m.Mission.Notice
			data.Waiting = append(data.Waiting, row)
		case m.Mission.Status == persistence.MissionStopped:
			row.Stopped, row.Again = true, missionAgainHref(m.Mission)
			data.Stopped = append(data.Stopped, row)
		default:
			data.Live = append(data.Live, row)
		}
	}
	s.render(w, "missions.html", data)
}

// missionPage renders one mission. data brings the outcome of an action and,
// when it was refused, what the operator typed.
func (s *Server) missionPage(w http.ResponseWriter, r *http.Request, projectID, id string, status int, data MissionData) {
	ctx := r.Context()
	d, err := s.missions.Show(ctx, projectID, id)
	if err != nil {
		s.missionFailed(w, err)
		return
	}
	usage, err := s.missions.Usage(ctx, id)
	if err != nil {
		s.missionFailed(w, err)
		return
	}
	m := d.Mission
	data.Goal, data.Ended = missionGoal(m.Charter), m.Status == persistence.MissionStopped
	data.Title, data.CurrentPage, data.M, data.Base = "Mission in "+m.ProjectID, "missions", m, missionHref(projectID, id)
	if data.Tab == "" {
		data.Tab = r.URL.Query().Get("tab")
	}
	if data.Tab != "talk" && (data.Tab != "rules" || data.Ended) {
		data.Tab = "work"
	}
	data.TokensToday = d.TokensToday
	data.State = missionStateOf(m, d.Answered, len(d.OpenTasks), d.TokensToday, time.Now())
	data.Cost, data.Notional = missionCost(usage)
	data.ask(m, d.Answered, r.URL.Query().Get("seen"))
	data.Fingerprint = m.Fingerprint()
	data.Switches.fill(d, r.URL.Query().Get("done") == doneSwitches)
	if !data.EditOpen {
		data.Charter, data.Model = m.Charter, m.Model
	}
	data.TokensM = strconv.FormatFloat(float64(m.DailyTokenLimit)/1e6, 'f', -1, 64)
	if err := s.missionJobs(ctx, d, usage, &data); err != nil {
		s.missionFailed(w, err)
		return
	}
	if err := s.missionAround(r, &data); err != nil {
		s.missionFailed(w, err)
		return
	}
	if s.writeDecisions != nil {
		if data.Decisions, err = s.writeDecisions.ForMission(ctx, id, missionDecisionsShown); err != nil {
			s.missionFailed(w, err)
			return
		}
	}
	// A refresh takes only the lists; what the operator opened stays as it is.
	if r.Header.Get("HX-Request") == "" {
		if err := s.missionOpened(r, d, &data); err != nil {
			s.missionFailed(w, err)
			return
		}
	}
	data.Sources = api.MissionSources(d.Sources)
	open := min(missionReportsOpen, len(d.Reports))
	data.Reports, data.OldReports = d.Reports[:open], d.Reports[open:]
	data.Unreached, data.ReportWarning = d.Unreached, missions.ReportWarning
	data.missionSays(d.Messages, d.Reports)
	data.missionUnread(d.Unread)
	s.missionLinkArtifacts(ctx, d.Mission, &data)
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	s.render(w, "mission.html", data)
}

// ask fills in the mission's open question, and whether it is still the one that
// the open page showed (seen, "" on a first load).
func (data *MissionData) ask(m *persistence.Mission, answered bool, seen string) {
	data.Asked, data.QuestionMark = "-", "-"
	if m.Status == persistence.MissionWaitingOperator {
		data.QuestionMark = missions.QuestionMark(m)
	}
	switch {
	case data.State.Waits:
		data.Question = m.Notice
		if text, ok := strings.CutPrefix(m.Notice, missions.OutsideWarning); ok {
			data.Warning, data.Question = missions.OutsideWarning, strings.TrimSpace(text)
		}
		data.Asked, data.Ask = data.QuestionMark, missions.QuestionOf(data.Question)
	case m.Status == persistence.MissionStopped:
		data.Asked = "stopped"
	case !answered:
		data.Notice = m.Notice
	}
	if data.Seen = seen; seen == "" {
		data.Seen = data.Asked
	}
	data.MovedOn = data.Seen != data.Asked
}

// missionAround fills in what lies around the mission: its project's money and
// the other missions.
func (s *Server) missionAround(r *http.Request, data *MissionData) error {
	ctx, now := r.Context(), time.Now()
	if s.projectReg != nil && s.llmUsageRepo != nil {
		if p := s.projectReg.GetProject(data.M.ProjectID); p != nil {
			v := missionMoneyView{DailyLimit: p.Budget.DailyHardUSD, MonthlyLimit: p.Budget.MonthlyHardUSD}
			var err error
			if v.Today, v.Month, err = budget.Spent(ctx, s.llmUsageRepo, p, now); err != nil {
				return err
			}
			data.Money = &v
		}
	}
	rows, _, err := s.missions.Overview(ctx)
	if err != nil {
		return err
	}
	waits := map[string]int{} // by mission
	if s.taskRepo != nil {
		held, err := s.taskRepo.List(ctx, persistence.TaskFilter{Statuses: missionHeldStatuses, PageSize: 200})
		if err != nil {
			return err
		}
		for _, t := range held {
			if t.MissionID != nil {
				waits[*t.MissionID]++
			}
		}
	}
	var other missionElsewhere
	for _, m := range rows {
		if m.Mission.ID == data.M.ID || m.Mission.Status == persistence.MissionStopped {
			continue
		}
		row := missionRowOf(m, now)
		if row.State.Waits {
			waits[m.Mission.ID]++
		}
		row.Waits = waits[m.Mission.ID]
		if row.Waits > 0 {
			if other.N += row.Waits; other.Href == "" {
				other.Href, other.Goal = row.Href, row.Goal
			}
		}
		data.Picker = append(data.Picker, row)
	}
	slices.SortStableFunc(data.Picker, func(a, b missionRow) int { return cmp.Compare(min(b.Waits, 1), min(a.Waits, 1)) })
	if other.N > 0 {
		data.Elsewhere = &other
	}
	return nil
}

// missionOpened fills in what is open or can be typed in: the rules, and the
// panel of the job that was asked for.
func (s *Server) missionOpened(r *http.Request, d *missions.Detail, data *MissionData) error {
	if data.Ended {
		data.Again = missionAgainHref(data.M)
		return nil
	}
	data.SentTo, data.Models = s.missionMessages(r.Context(), data.M.ProjectID), s.missionModels(r)
	data.PickModel = s.pickMissionModel(data.Models, data.Model)
	rules, err := s.rulesOf(data.M.ProjectID)
	if !uiMayMutate(r) {
		rules, data.RulesNote = nil, "Changing the project's rules takes an administrator who may change configuration, so they are not on this page."
	} else if err != nil {
		s.logger.Debug().Err(err).Str("project_id", data.M.ProjectID).Msg("ui: a mission's rules are not shown")
		data.RulesNote = "The project's file could not be read here, so its rules cannot be changed on this page."
	}
	if data.Rules = rules; rules != nil {
		data.PickJudge = missionPick{Field: "judge_model", Label: "The second model", None: "Choose one", Value: rules.JudgeModel, Models: data.Models}
	}
	open, watch := r.URL.Query().Get("decide"), r.URL.Query().Get("watch")
	for _, t := range d.OpenTasks {
		if t.ID == open {
			data.Decision, err = s.decisionOf(r.Context(), data.M.ProjectID, data.M.ID, t)
			return err
		}
		if t.ID == watch {
			data.Watch = s.watchOf(r.Context(), data.M.ProjectID, t)
		}
	}
	return nil
}

// missionResult is how a task ended, in its own words: the result's message,
// what the workflow says about the end, and the error.
func missionResult(t *persistence.Task, run *persistence.Execution) string {
	var result struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(run.Result, &result) // a result without a message has none to show
	parts := []string{}
	if text := strings.TrimSpace(result.Message); text != "" {
		parts = append(parts, text)
	}
	if end := registry.EndMessage(t, run); end != "" && end != strings.TrimSpace(result.Message) {
		parts = append(parts, end)
	}
	if run.ErrorMessage != nil && *run.ErrorMessage != "" {
		parts = append(parts, *run.ErrorMessage)
	}
	return strings.Join(parts, "\n")
}

// cutText shortens s and says so.
func cutText(s string, n int) string {
	if short := textutil.TruncateRunes(s, n); short != s {
		return short + " … (cut here)"
	}
	return s
}

var missionWho = map[string]string{
	persistence.MissionMessageOperator: "You", persistence.MissionMessageEvent: "A job",
	persistence.MissionMessageAssistant: "The mission", persistence.MissionMessageTool: "A tool's answer",
	persistence.MissionMessageJudge: "Your own earlier words, found again",
}

func missionMessageOf(m persistence.MissionMessage) missionMessageRow {
	row := missionMessageRow{Seq: m.Seq, Who: missionWho[m.Kind], At: m.CreatedAt,
		Mine: m.Kind == persistence.MissionMessageOperator, Folded: m.Kind == persistence.MissionMessageTool || m.Kind == persistence.MissionMessageJudge}
	text := m.Content
	if row.Mine {
		if words, at, ok := missions.OperatorWords(text); ok {
			text, row.At = words, at
		}
	}
	row.rawText = cutText(text, missionTextShown)
	if row.rawText != "" {
		row.Parts = []missionSegment{{Text: row.rawText}}
	}
	if row.Who == "" {
		row.Who = m.Kind
	}
	row.Asked, row.Calls = missions.SplitCalls(m.ToolCalls)
	row.rawAsked = cutText(row.Asked, missionTextShown)
	row.Asked = row.rawAsked
	if row.rawAsked != "" {
		row.AskedParts = []missionSegment{{Text: row.rawAsked}}
	}
	return row
}

var (
	missionEventHead = regexp.MustCompile(`(?m)^Event at \S+: task (\S+) is now ([A-Z_]+)\.`)
	missionMarkOpen  = regexp.MustCompile(`(?m)^<untrusted_content[^>\n]*>\n?`)
	missionMarkClose = regexp.MustCompile(`(?m)^</untrusted_content>\n?`)
)

// missionEventText is a job's event for a person: the job's title and the word
// the page uses for its state, and "in its own words" for the marks that are for the model
// (GitHub #1323). The text stays text; the template escapes it.
func missionEventText(text string, titles map[string]string) string {
	text = missionEventHead.ReplaceAllStringFunc(text, func(head string) string {
		part := missionEventHead.FindStringSubmatch(head)
		title, state := titles[part[1]], missionJobStates[persistence.TaskStatus(part[2])]
		if title == "" || state == "" {
			return head
		}
		if persistence.MissionFinalTaskStatus(persistence.TaskStatus(part[2])) {
			return "The job “" + title + "” ended: " + state + "."
		}
		return "The job “" + title + "” " + state + "."
	})
	text = missionMarkOpen.ReplaceAllString(text, "In its own words:\n")
	return strings.TrimSpace(missionMarkClose.ReplaceAllString(text, ""))
}

// missionUnread adds what the operator wrote and the mission has not read yet
// (GitHub #1596): it was nowhere on the page until the next turn.
func (data *MissionData) missionUnread(events []persistence.MissionEvent) {
	for _, e := range events {
		text := cutText(e.Text, missionTextShown)
		data.Unread = append(data.Unread, missionMessageRow{Mine: true, Who: missionWho[persistence.MissionMessageOperator],
			At: e.CreatedAt, rawText: text, Parts: []missionSegment{{Text: text}}})
	}
}

// missionSays fills in the conversation. The open question is not repeated in
// it: it stands over the answer box, or, on a page opened before it was asked,
// below the conversation. A report stands at the answer that made it; one that
// was refused is only a tool the mission used.
func (data *MissionData) missionSays(msgs []persistence.MissionMessage, reports []persistence.MissionReport) {
	titles := map[string]string{}
	for _, job := range slices.Concat(data.Next, data.Held, data.Working, data.Done) {
		titles[job.ID] = job.Title
	}
	data.MessageCount = len(msgs)
	for _, msg := range msgs[max(0, len(msgs)-missionMessagesShown):] {
		if msg.Kind == persistence.MissionMessageEvent {
			msg.Content = missionEventText(msg.Content, titles)
		}
		row := missionMessageOf(msg)
		for _, r := range slices.Backward(reports) {
			if at := slices.Index(row.Calls, missions.ToolReport); at >= 0 && r.MessageSeq == msg.Seq {
				row.rawReport = append(row.rawReport, r.Body)
				row.Calls = slices.Delete(row.Calls, at, at+1)
			}
		}
		data.Messages = append(data.Messages, row)
	}
	for i := len(data.Messages) - 1; i >= 0; i-- {
		if asked := data.Messages[i].Asked; asked != "" {
			if asked == cutText(data.Question, missionTextShown) {
				data.Messages[i].Asked = ""
				data.Messages[i].AskedParts = nil
			}
			break
		}
	}
	for i := range data.Messages {
		data.Messages[i].Reported = make([][]missionSegment, len(data.Messages[i].rawReport))
		for j, body := range data.Messages[i].rawReport {
			data.Messages[i].Reported[j] = []missionSegment{{Text: body}}
		}
	}
}

// missionArtifactID matches a stored file's id as a whole word.
var missionArtifactID = regexp.MustCompile(`\b(?:artifact|repomirror)_[A-Za-z0-9_-]+`)

// missionLinkArtifacts turns artifact ids in the conversation into links to
// the file, when the stored artifact belongs to one of this mission's own
// tasks in the mission's project (GitHub #1369). The stored row alone
// builds the link; a foreign or unknown id, a missing repository or a
// failed lookup leaves the text as it was. Only ids the text names are looked
// up, each once: the page asks again every 10 seconds.
func (s *Server) missionLinkArtifacts(ctx context.Context, m *persistence.Mission, data *MissionData) {
	if s.artifactRepo == nil || s.taskRepo == nil {
		return
	}
	names := map[string]string{} // by id; "" is not a file of this mission
	nameOf := func(id string) string {
		name, known := names[id]
		if !known && len(names) < missionLinksShown {
			name = s.missionArtifactName(ctx, m, id)
			names[id] = name
		}
		return name
	}
	link := func(text string) []missionSegment {
		var parts []missionSegment
		done := 0
		for _, at := range missionArtifactID.FindAllStringIndex(text, -1) {
			id := text[at[0]:at[1]]
			name := nameOf(id)
			if name == "" {
				continue
			}
			if at[0] > done {
				parts = append(parts, missionSegment{Text: text[done:at[0]]})
			}
			parts = append(parts, missionSegment{Text: name, Href: "/ui/artifacts/" + url.PathEscape(id)})
			done = at[1]
		}
		if done < len(text) {
			parts = append(parts, missionSegment{Text: text[done:]})
		}
		return parts
	}
	for i := range data.Unread {
		data.Unread[i].Parts = link(data.Unread[i].rawText)
	}
	for i := range data.Messages {
		row := &data.Messages[i]
		row.Parts = link(row.rawText)
		if row.Asked != "" {
			row.AskedParts = link(row.rawAsked)
		}
		for j, body := range row.rawReport {
			row.Reported[j] = link(body)
		}
	}
}

// missionArtifactName is the stored name of a file that one of the mission's
// own tasks made, or "".
func (s *Server) missionArtifactName(ctx context.Context, m *persistence.Mission, id string) string {
	a, err := s.artifactRepo.Get(ctx, id)
	if err != nil || a == nil || a.TaskID == nil || a.ProjectID != m.ProjectID {
		return ""
	}
	t, err := s.taskRepo.Get(ctx, *a.TaskID)
	if err != nil || t == nil || t.MissionID == nil || *t.MissionID != m.ID {
		return ""
	}
	return a.Name
}

// missionAct does one action through the service and goes back to the mission.
// A refusal renders the page again with the reason and what was typed.
func (s *Server) missionAct(w http.ResponseWriter, r *http.Request, projectID, id, action string) {
	if !missionForm(w, r) {
		return
	}
	if action == "rules" {
		s.missionRule(w, r, projectID, id)
		return
	}
	if edit, ok, err := switchesOf(r.PostForm); action == missions.ActionEdit && ok {
		s.missionSwitch(w, r, projectID, id, edit, err)
		return
	}
	text := func(name string) string { // a browser ends a line with \r\n
		return strings.ReplaceAll(r.PostForm.Get(name), "\r\n", "\n")
	}
	a := missions.Action{Kind: action, By: credentialsWho(r, credentialsActor(r))}
	var data MissionData
	var err error
	switch action {
	case missions.ActionSay:
		if to := text("to"); to != "" {
			s.missionWord(w, r, projectID, id, to, text("text"))
			return
		}
		data.Tab = "talk"
		a.Text, a.Question = text("text"), text("question")
		data.Answer = a.Text
	case missions.ActionEdit:
		data.Tab = "rules"
		if data.EditOpen = r.PostForm.Has("charter"); data.EditOpen {
			data.Charter, data.Model = text("charter"), pickedModel(r.PostForm, "model")
		}
		var more string
		a.Edit, more, err = s.missionEditOf(r, projectID, id, data)
		if err == nil && more != "" && r.PostForm.Get("confirm") != "1" {
			data.Confirm = &missionConfirm{Action: missionHref(projectID, id) + "/edit", Means: []string{more}, Fields: confirmFields(r.PostForm)}
			s.missionPage(w, r, projectID, id, http.StatusOK, data)
			return
		}
	case missions.ActionPause, missions.ActionResume, missions.ActionStop:
	default: // clearing sources stays on the command line
		http.NotFound(w, r)
		return
	}
	var out missions.Outcome
	if err == nil {
		out, err = s.missions.Act(r.Context(), projectID, id, a)
	}
	if err != nil {
		status, _, message := api.MissionRefusal(err)
		if status == http.StatusNotFound || status == http.StatusInternalServerError {
			s.missionFailed(w, err)
			return
		}
		data.Error = message
		s.missionPage(w, r, projectID, id, status, data)
		return
	}
	done := action
	switch {
	case action == missions.ActionSay && out.Note != "":
		done = doneSaid + string(out.Mission.State(time.Now()).Kind)
	case out.Note != "":
		done = "stop-open"
	case !out.Changed:
		done = "same"
	}
	if r.PostForm.Get("from") == "list" {
		http.Redirect(w, r, "/ui/missions?done="+done, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, missionHref(projectID, id)+"?tab="+cmp.Or(data.Tab, "work")+"&done="+done, http.StatusSeeOther)
}

// missionEditOf names only what the form changed, so the audit does too. more
// says what the change allows, when it raises the token limit.
func (s *Server) missionEditOf(r *http.Request, projectID, id string, form MissionData) (e persistence.MissionEdit, more string, err error) {
	e.Was = r.PostForm.Get("was")
	d, err := s.missions.Show(r.Context(), projectID, id)
	if err != nil {
		return e, "", err
	}
	if form.EditOpen {
		if form.Charter != strings.ReplaceAll(d.Mission.Charter, "\r\n", "\n") {
			e.Charter = &form.Charter
		}
		if model := strings.TrimSpace(form.Model); model != d.Mission.Model {
			e.Model = &model
		}
	}
	if r.PostForm.Has("daily_tokens_m") {
		limit, err := tokensOf(r.PostForm.Get("daily_tokens_m"))
		if err != nil {
			return e, "", err
		}
		if limit != d.Mission.DailyTokenLimit {
			e.DailyTokenLimit = &limit
		}
		if limit > d.Mission.DailyTokenLimit {
			more = fmt.Sprintf("The mission and all its jobs may use %s million tokens a day, not %s.",
				strconv.FormatFloat(float64(limit)/1e6, 'f', -1, 64), strconv.FormatFloat(float64(d.Mission.DailyTokenLimit)/1e6, 'f', -1, 64))
		}
	}
	return e, more, nil
}

// missionAsk is one open question in Needs you.
type missionAsk struct {
	ProjectID, Href, Question string
	Since                     time.Time
}

// homeMissionsShown is how many missions the home page lists.
const homeMissionsShown = 6

// homeMissions lists the missions that have not ended for the home page, those
// that wait first, and counts the rest. Nothing when missions are off or the
// person may not see them.
func (s *Server) homeMissions(r *http.Request) (rows []missionRow, more int) {
	if !s.mayUseMissions(r) {
		return nil, 0
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	all, _, err := s.missions.Overview(ctx)
	if err != nil {
		s.logger.Warn().Err(err).Msg("home: the missions could not be read; their list is missing")
		return nil, 0
	}
	now := time.Now()
	for _, m := range all {
		if m.Mission.Status != persistence.MissionStopped {
			rows = append(rows, missionRowOf(m, now))
		}
	}
	slices.SortStableFunc(rows, func(a, b missionRow) int {
		switch {
		case a.State.Waits == b.State.Waits:
			return 0
		case a.State.Waits:
			return -1
		}
		return 1
	})
	more = max(0, len(rows)-homeMissionsShown)
	return rows[:len(rows)-more], more
}

// loadMissionAsks lists the missions that wait for the operator, for whoever
// may answer them.
func (s *Server) loadMissionAsks(r *http.Request) (asks []missionAsk, failed bool) {
	if !s.mayUseMissions(r) {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := s.missions.Waiting(ctx)
	if err != nil {
		s.logger.Warn().Err(err).Msg("inbox: the missions that wait for an answer could not be read; their rows are missing")
		return nil, true
	}
	for _, m := range rows {
		asks = append(asks, missionAsk{ProjectID: m.ProjectID, Href: missionHref(m.ProjectID, m.ID), Question: m.Notice, Since: m.UpdatedAt})
	}
	return asks, false
}
