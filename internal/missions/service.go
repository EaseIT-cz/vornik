// Package missions runs missions: stored conversations that events wake up
// (GitHub #1230; LLD https://docs.vornik.io,
// section 10). The rows, the inbox and the fence are in internal/persistence;
// the turn itself is the dispatcher's chat loop.
package missions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taskcancel"
	"vornik.io/vornik/internal/taskcreate"
)

// The limits of design section 10.7 that the database does not hold.
const (
	DefaultDailyTokens = 5_000_000
	maxCharterChars    = 8_000
	minWindow          = 40_000
	maxModelCalls      = 20
	maxTurnsAtOnce     = 2
	maxIdleTurns       = 5
	maxFailedTurns     = 3
	minSelfWake        = 5 * time.Minute
	longWait           = 31 * 24 * time.Hour // a longer sleep is asked back once
	idleWake           = 6 * time.Hour

	scanEvery    = 10 * time.Second
	leaseFor     = 2 * time.Minute
	renewEvery   = 30 * time.Second
	noticeRetry  = 5 * time.Minute
	maxEventText = 4_000
	// maxSteered is how many questions in a row the judge may answer before the
	// operator is asked again.
	maxSteered = 3
)

// Deps are what a mission needs from the daemon.
type Deps struct {
	Missions   persistence.MissionRepository
	Tasks      persistence.TaskRepository
	Executions interface {
		GetByTaskID(ctx context.Context, taskID string) (*persistence.Execution, error)
		List(ctx context.Context, filter persistence.ExecutionFilter) ([]*persistence.Execution, error)
	}
	Artifacts interface {
		List(ctx context.Context, filter persistence.ArtifactFilter) ([]*persistence.Artifact, error)
	}
	Project func(id string) *registry.Project
	// Config is where the starting points look for swarms and workflows (10.22).
	Config interface {
		GetSwarm(id string) *registry.Swarm
		ListWorkflows() []*registry.Workflow
	}
	// Turn runs one turn of the chat loop (dispatcher.Agent.Process).
	Turn func(ctx context.Context, req dispatcher.Request) dispatcher.Result
	// CreateTask is the shared task creator.
	// Issue reads the issue a task is to work on, and returns the job that lets
	// the task open a draft for it (design 10.15). Its error is what the model
	// reads. Nil where no forge is wired.
	Issue func(ctx context.Context, project *registry.Project, workflowID string, number int) (*forge.ForgeJob, error)
	// Issues reads one page of the open issues of the repository Issue works on,
	// the oldest first (design 10.21). Nil where no forge is wired.
	Issues func(ctx context.Context, project *registry.Project, page int) (repo string, list forge.IssueList, err error)
	// Draft returns what reads the drafts of the repository Issue works on
	// (design 10.24). Nil where no forge is wired.
	Draft      func(ctx context.Context, project *registry.Project, workflowID string) (reader forge.DraftReader, repo string, err error)
	CreateTask func(ctx context.Context, p taskcreate.Params) (*persistence.Task, error)
	// CircuitOpen is the autonomy circuit breaker over a project's recent tasks.
	CircuitOpen func(project *registry.Project, tasks []*persistence.Task, now time.Time) (string, bool)
	// Teardown is the executor; nil when none runs.
	Teardown taskcancel.Teardown
	// Notify sends a text to the project's operators.
	Notify func(ctx context.Context, projectID, subject, body string) error
	// Reaches reports whether Notify has somebody to send to. nil means yes.
	Reaches func(projectID string) bool
	// Channel names what Notify sends on: telegram, slack, email. May be nil.
	Channel func() string
	// Origin is the console's public address, "" when none is configured. May be nil.
	Origin func() string
	// Replies sends the answers owed to people who wrote from a chat
	// (internal/missiontalk); nil when no chat can. No switch of the mission's
	// own messages applies: these are replies.
	Replies func(ctx context.Context)
	// Steer looks for the answer to a question in what the operator wrote and
	// returns the operator's own words (GitHub #1288). Without them, with or
	// without an error, the operator is asked. nil means always.
	Steer func(ctx context.Context, m *persistence.Mission, msgs []persistence.MissionMessage, question string) (string, error)
	// Scrub is the secrets checkpoint every stored text passes.
	Scrub func(string) string
	// Tools names what the project's connected MCP servers offer now.
	Tools func(projectID string) []string
	// ReadOnlyTool reports whether an MCP tool only reads.
	ReadOnlyTool func(projectID, tool string) bool
	// CostCap says why the project's cost cap allows no more work, "" when it does.
	CostCap func(ctx context.Context, project *registry.Project, now time.Time) (string, error)
	// ModelKnown and Window describe the model catalogue. "" is the chat
	// model; a window of 0 is unknown.
	ModelKnown func(model string) bool
	Window     func(model string) int
	// Leader reports whether this daemon runs the loop.
	Leader func() bool
	Now    func() time.Time
	Log    zerolog.Logger
}

// turnKey is one turn: an old turn of a mission may still wind down while a
// new one runs.
type turnKey struct {
	mission string
	turn    int64
}

// Service is the wake loop and the operator's actions.
type Service struct {
	Deps

	mu      sync.Mutex
	running map[turnKey]context.CancelFunc
	// noticeAfter holds back a notice that could not be sent.
	noticeAfter map[string]time.Time
	turns       sync.WaitGroup

	// beforeCreate and afterCreate are test hooks around a task creation,
	// afterClaim one between the claim of a turn and its start.
	beforeCreate, afterCreate, afterClaim func()
	// afterReport runs between a stored report and its result.
	afterReport func()
}

// New builds the service. It does nothing until Run.
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{Deps: d, running: map[turnKey]context.CancelFunc{}, noticeAfter: map[string]time.Time{}}
}

// Run scans until ctx ends, then waits for the running turns to let go.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(scanEvery)
	defer tick.Stop()
	for {
		if s.Leader == nil || s.Leader() {
			s.Tick(ctx)
		}
		select {
		case <-ctx.Done():
			s.turns.Wait()
			return
		case <-tick.C:
		}
	}
}

// Tick is one scan: finish stops, send notices, reports and job results, end sleeps whose limit is
// gone, start due turns.
func (s *Service) Tick(ctx context.Context) {
	s.finishStops(ctx)
	s.sendNotices(ctx)
	s.sendReports(ctx)
	s.sendJobResults(ctx)
	if s.Replies != nil {
		s.Replies(ctx) // after the notices: a question goes to a chat once
	}
	s.endLimitSleeps(ctx)
	for ctx.Err() == nil && s.freeTurn() {
		now := s.Now()
		m, err := s.Missions.ClaimDue(ctx, now, now.Add(leaseFor))
		if errors.Is(err, persistence.ErrNotFound) {
			return
		}
		if err != nil {
			s.Log.Error().Err(err).Msg("missions: could not look for due missions")
			return
		}
		if s.afterClaim != nil {
			s.afterClaim()
		}
		turnCtx, cancel := context.WithCancel(ctx)
		s.mu.Lock()
		key := turnKey{m.ID, m.TurnNo}
		s.running[key] = cancel
		s.mu.Unlock()
		s.turns.Add(1)
		go func() {
			defer s.turns.Done()
			defer func() {
				cancel()
				s.mu.Lock()
				delete(s.running, key)
				s.mu.Unlock()
			}()
			s.runTurn(turnCtx, cancel, m)
		}()
	}
}

// clean makes a text storable: the bytes Postgres refuses go first, so they
// cannot hide a secret from the detector.
func (s *Service) clean(text string) string { return s.Scrub(persistence.CleanText(text)) }

func (s *Service) freeTurn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.running) < maxTurnsAtOnce
}

// finishStops cancels the open tasks of stopped missions. Stop calls it at
// once; the scan repeats it, so a restart in the middle of a stop leaves
// nothing open.
func (s *Service) finishStops(ctx context.Context) {
	if err := s.cancelStopped(ctx); err != nil {
		s.Log.Error().Err(err).Msg("missions: could not cancel every task of a stopped mission; the next scan tries again")
	}
}

func (s *Service) cancelStopped(ctx context.Context) error {
	ids, err := s.Missions.StoppedOpenTasks(ctx)
	for _, id := range ids {
		out, cerr := taskcancel.Cancel(ctx, s.Tasks, s.Teardown, id, persistence.CancellableTaskStatuses())
		err = errors.Join(err, cerr, out.TeardownErr)
	}
	return err
}

// sendNotices sends what is stored and not marked sent. A restart between
// the two can send a notice twice, never lose it.
func (s *Service) sendNotices(ctx context.Context) {
	waiting, err := s.Missions.UnsentNotices(ctx)
	if err != nil {
		s.Log.Error().Err(err).Msg("missions: could not read the unsent notices")
		return
	}
	now := s.Now()
	for _, m := range waiting {
		if now.Before(s.noticeAfter[m.ID]) {
			continue
		}
		how := ""
		if m.NoticeType == persistence.MissionNoticeNeeds {
			how = "Answer"
		}
		body := shortNotice(m.Notice) + s.footer(m, how)
		if err := s.Notify(ctx, m.ProjectID, fmt.Sprintf("Mission %s in project %s", m.ID, m.ProjectID), body); err != nil {
			s.noticeAfter[m.ID] = now.Add(noticeRetry)
			s.Log.Warn().Err(err).Str("mission_id", m.ID).Dur("retry_in", noticeRetry).Msg("missions: a notice for the operator could not be sent")
			continue
		}
		delete(s.noticeAfter, m.ID)
		if err := s.Missions.MarkNoticeSent(ctx, m.ID, m.Notice, now); err != nil {
			s.Log.Error().Err(err).Str("mission_id", m.ID).Msg("missions: a sent notice could not be marked; it may be sent again")
		}
	}
}

// ErrInvalid is wrapped by every refusal that the caller can correct.
var ErrInvalid = errors.New("invalid mission request")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, args...)...)
}

// StartParams describe a new mission.
type StartParams struct {
	ProjectID   string
	Charter     string
	Model       string
	DailyTokens int64
	// Reports is how its reports reach the operator; "" is not at all. Notify
	// has the other switches; by default only "needs you" is on.
	Reports   string
	Notify    persistence.MissionNotify
	CreatedBy string
}

// Start stores a new mission; its first turn runs at the next scan.
func (s *Service) Start(ctx context.Context, p StartParams) (*persistence.Mission, error) {
	project := s.Project(p.ProjectID)
	if project == nil || project.IsArchived() {
		return nil, invalid("there is no active project %q", p.ProjectID)
	}
	charter, err := s.checkCharter(p.Charter)
	if err != nil {
		return nil, err
	}
	if err := s.checkModel(p.Model); err != nil {
		return nil, err
	}
	if p.DailyTokens < 0 {
		return nil, invalid("the daily token limit is negative")
	}
	if p.DailyTokens == 0 {
		p.DailyTokens = DefaultDailyTokens
	}
	if p.Reports == "" {
		p.Reports = persistence.MissionReportsNone
	}
	if err := checkReportMode(p.Reports); err != nil {
		return nil, err
	}
	now := s.Now()
	m := &persistence.Mission{
		ID: persistence.GenerateID("msn"), ProjectID: p.ProjectID, Charter: charter, Model: p.Model,
		Status: persistence.MissionActive, NextWakeAt: &now, DailyTokenLimit: p.DailyTokens,
		ReportMode: p.Reports, NotifyNeeds: chosen(p.Notify.NeedsYou, true), NotifyJobs: chosen(p.Notify.JobResults, false),
		NotifyStatus: chosen(p.Notify.Status, false), CreatedBy: p.CreatedBy, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.Missions.Create(ctx, m); err != nil {
		return nil, err
	}
	return m, nil
}

// chosen is the switch, or its default when nobody set it.
func chosen(on *bool, def bool) bool {
	if on == nil {
		return def
	}
	return *on
}

func (s *Service) checkCharter(text string) (string, error) {
	charter := strings.TrimSpace(persistence.CleanText(text))
	switch n := utf8.RuneCountInString(charter); {
	case n == 0:
		return "", invalid("the charter is empty: say what the mission is for and what it must not do")
	case n > maxCharterChars:
		return "", invalid("the charter has %d characters, the maximum is %d", n, maxCharterChars)
	}
	if s.Scrub(charter) != charter {
		return "", invalid("the charter seems to contain a secret; take it out")
	}
	if _, err := questionLimit(charter); err != nil {
		return "", err
	}
	return charter, nil
}

func (s *Service) checkModel(model string) error {
	if model != "" && !s.ModelKnown(model) {
		return invalid("the model %q is not in this daemon's model catalogue", model)
	}
	window := s.Window(model)
	if window <= 0 {
		return invalid("the context size of the model is not known; set it in runtime.agent_llm.model_limits, or chat.context_size for the chat model")
	}
	if window < minWindow {
		return invalid("the model's context size is %d tokens; a mission needs at least %d", window, minWindow)
	}
	return nil
}

// Edit changes a mission's charter, model or daily limit, with the checks of a
// start. A turn that runs now ends under the old ones; the next has the new.
// Which messages reach the operator is not the mission's business: that change
// alone neither tells nor wakes it.
func (s *Service) Edit(ctx context.Context, id string, e persistence.MissionEdit, entry *persistence.AdminAuditEntry) error {
	var notice []string
	if e.Charter != nil {
		charter, err := s.checkCharter(*e.Charter)
		if err != nil {
			return err
		}
		e.Charter = &charter
		notice = append(notice, "The operator changed the charter; it is the one above.")
	}
	if e.Model != nil {
		if err := s.checkModel(*e.Model); err != nil {
			return err
		}
		notice = append(notice, "The mission runs on another model from now on.")
	}
	if e.DailyTokenLimit != nil {
		if *e.DailyTokenLimit <= 0 {
			return invalid("the daily token limit must be more than 0")
		}
		notice = append(notice, fmt.Sprintf("The daily token limit is now %d.", *e.DailyTokenLimit))
	}
	if e.ReportMode != nil {
		if err := checkReportMode(*e.ReportMode); err != nil {
			return err
		}
	} else if len(notice) == 0 && e.Notify == (persistence.MissionNotify{}) {
		return invalid("nothing to change: give a charter, a model, a daily token limit or a switch for its messages")
	}
	e.Notice = strings.Join(notice, " ")
	return s.Missions.Edit(ctx, id, e, s.Now(), entry)
}

// Say puts the operator's words in the mission's inbox.
func (s *Service) Say(ctx context.Context, id, text string) error {
	text, err := s.operatorWords(text)
	if err != nil {
		return err
	}
	return s.Missions.AddOperatorMessage(ctx, id, text, s.Now())
}

// operatorWords checks a message of the operator and makes it storable.
func (s *Service) operatorWords(text string) (string, error) {
	if text = strings.TrimSpace(persistence.CleanText(text)); text == "" {
		return "", invalid("the message is empty")
	}
	if n := utf8.RuneCountInString(text); n > maxCharterChars {
		return "", invalid("the message has %d characters, the maximum is %d", n, maxCharterChars)
	}
	return s.Scrub(text), nil
}

// Pause fences a running turn and lets open tasks finish.
func (s *Service) Pause(ctx context.Context, id string) (bool, error) {
	changed, err := s.Missions.Pause(ctx, id, s.Now())
	if changed {
		s.cancelTurn(id)
	}
	return changed, err
}

// Resume wakes a paused mission for one turn over what happened meanwhile.
func (s *Service) Resume(ctx context.Context, id string) (bool, error) {
	return s.Missions.Resume(ctx, id, s.Now())
}

// Stop is final: STOPPED is stored first, so nothing new is created, then the
// running model call and every open task are cancelled.
func (s *Service) Stop(ctx context.Context, id string) (bool, error) {
	changed, err := s.Missions.Stop(ctx, id, s.Now())
	if err != nil {
		return changed, err
	}
	s.cancelTurn(id)
	return changed, s.cancelStopped(ctx)
}

func (s *Service) cancelTurn(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, cancel := range s.running {
		if key.mission == id {
			cancel()
		}
	}
}

// Detail is one mission with what only the running system knows.
type Detail struct {
	Mission     *persistence.Mission
	OpenTasks   []*persistence.Task
	TokensToday int64
	Messages    []persistence.MissionMessage
	Pending     int
	// Answered: the operator wrote and the mission has not read it yet. Unread
	// are those messages.
	Answered bool
	Unread   []persistence.MissionEvent
	// Sources is the outside text the mission has read, not yet cleared.
	Sources []persistence.MissionSource
	// Reports are the newest things it told the operator, the newest first.
	Reports []persistence.MissionReport
	// Unreached: no channel brings anything of this project to an operator.
	Unreached bool
	// Channel is what brings them otherwise, "" when it is not known.
	Channel string
}

// Show reads one mission of a project; persistence.ErrNotFound when the
// project has no such mission.
func (s *Service) Show(ctx context.Context, projectID, id string) (*Detail, error) {
	m, err := s.ofProject(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	d := &Detail{Mission: m, Unreached: s.Reaches != nil && !s.Reaches(projectID)}
	if s.Channel != nil && !d.Unreached {
		d.Channel = s.Channel()
	}
	if d.OpenTasks, err = s.openTasks(ctx, id); err != nil {
		return nil, err
	}
	if d.TokensToday, err = s.Missions.TokensToday(ctx, id, s.Now()); err != nil {
		return nil, err
	}
	// The inbox before the transcript: a message that a turn takes in between is
	// then in both, never in none.
	pending, err := s.Missions.PendingEvents(ctx, id)
	if err != nil {
		return nil, err
	}
	if d.Messages, err = s.Missions.Messages(ctx, id); err != nil {
		return nil, err
	}
	d.Pending, d.Answered = len(pending), fromOperator(pending)
	for _, e := range pending {
		if e.Kind == persistence.MissionEventOperator && !s.taken(d.Messages, e) {
			e.Text = s.clean(e.Text) // as a turn stores it
			d.Unread = append(d.Unread, e)
		}
	}
	if d.Sources, err = s.Missions.Sources(ctx, id); err != nil {
		return nil, err
	}
	if d.Reports, err = s.Missions.Reports(ctx, id, reportsShown); err != nil {
		return nil, err
	}
	return d, nil
}

// taken: the event is already in the transcript.
func (s *Service) taken(msgs []persistence.MissionMessage, e persistence.MissionEvent) bool {
	text := s.clean(operatorMessage(e))
	return slices.ContainsFunc(msgs, func(m persistence.MissionMessage) bool {
		return m.Kind == persistence.MissionMessageOperator && m.Content == text
	})
}

// operatorMessage is the operator's message as the mission reads it.
// OperatorWords takes it apart again.
func operatorMessage(e persistence.MissionEvent) string {
	return operatorWrote + e.CreatedAt.Format(time.RFC3339) + ":\n" + e.Text
}

const operatorWrote = "The operator wrote at "

// OperatorWords is what the operator wrote and when, from a stored message.
// Text in another form comes back whole, with ok false.
func OperatorWords(content string) (text string, at time.Time, ok bool) {
	head, text, found := strings.Cut(content, ":\n")
	stamp, ours := strings.CutPrefix(head, operatorWrote)
	at, err := time.Parse(time.RFC3339, stamp)
	if !found || !ours || err != nil {
		return content, time.Time{}, false
	}
	return text, at, true
}

// Untaint clears what the mission has read, by a person who vouches for it,
// and returns what was cleared. entry records it, in the same transaction.
// Tasks that exist keep their copies.
func (s *Service) Untaint(ctx context.Context, id string, entry *persistence.AdminAuditEntry) ([]persistence.MissionSource, error) {
	return s.Missions.ClearSources(ctx, id, s.Now(), entry)
}

// List returns a project's missions, newest first.
func (s *Service) List(ctx context.Context, projectID string) ([]*persistence.Mission, error) {
	return s.Missions.List(ctx, projectID)
}

// openTasks lists the tasks below a mission that have not ended, at any depth.
func (s *Service) openTasks(ctx context.Context, id string) ([]*persistence.Task, error) {
	return s.Tasks.List(ctx, persistence.TaskFilter{MissionID: &id, Statuses: persistence.CancellableTaskStatuses(), PageSize: 200})
}

func estimateTokens(texts ...string) int {
	n := 0
	for _, t := range texts {
		n += len(t)
	}
	return n / 3 // cautious: code and JSON take more tokens a character than prose
}

func estimateMessages(msgs []chat.Message) int {
	n := 0
	for _, m := range msgs {
		n += estimateTokens(m.Content) + 4
		for _, c := range m.ToolCalls {
			n += estimateTokens(c.Function.Name, c.Function.Arguments)
		}
	}
	return n
}
