package persistence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Missions: a stored conversation that events wake up (GitHub #1230; LLD
// https://docs.vornik.io, section 10).

// MissionStatus is what a mission may do next.
type MissionStatus string

const (
	// MissionActive wakes by any event or by its wake time.
	MissionActive MissionStatus = "ACTIVE"
	// MissionWaitingOperator wakes only by a message from the operator.
	MissionWaitingOperator MissionStatus = "WAITING_OPERATOR"
	// MissionPaused does not wake; its events are kept.
	MissionPaused MissionStatus = "PAUSED"
	// MissionStopped is final.
	MissionStopped MissionStatus = "STOPPED"
)

// Limits every mission has (design section 10.5).
const (
	// MissionMaxOpenTasks bounds the open tasks a mission itself created.
	MissionMaxOpenTasks = 5
	// MissionMaxRunningTasks bounds the running tasks of all missions
	// together, at any depth. LeaseTask applies it.
	MissionMaxRunningTasks = 2
)

// What refuses a mission's write or a task that carries a mission's id.
var (
	// ErrMissionFenced: the turn no longer holds the mission. Another turn
	// took it, or the operator paused or stopped it.
	ErrMissionFenced = errors.New("the mission's turn no longer holds the mission")
	// ErrMissionStopped: a stopped mission gets no new task.
	ErrMissionStopped = errors.New("the mission is stopped: no new task is created for it")
	// ErrMissionChanged: the mission is no longer what the edit was made from.
	ErrMissionChanged = errors.New("the mission was changed since you read it")
	// ErrMissionTaskCap: the mission has MissionMaxOpenTasks open, or the
	// lower limit of its project.
	ErrMissionTaskCap = errors.New("the mission has its maximum of open tasks: wait for one to end or cancel one")
	// ErrMissionDailyLimit: today's tokens are used up.
	ErrMissionDailyLimit = errors.New("the mission has used its tokens for today")
	// ErrMissionReportCap: the mission made its reports of today.
	ErrMissionReportCap = errors.New("the mission has made all its reports of today")
)

// Mission is one row of missions.
type Mission struct {
	ID        string
	ProjectID string
	// Charter is the goal, limits and checkpoints in the operator's words.
	Charter string
	// Model is the mission's own model; empty means the model chat uses.
	Model  string
	Status MissionStatus
	// TurnNo fences the turn: every write of a turn is conditional on it.
	TurnNo int64
	// LeaseExpiresAt is set while a turn runs. A lease in the past is a turn
	// that was interrupted.
	LeaseExpiresAt *time.Time
	NextWakeAt     *time.Time
	// NotBefore keeps the mission asleep whatever happens until the next day at
	// a limit (FailedTurns is 0 then). After a failed turn it is the next try,
	// which a message of the operator brings forward.
	NotBefore       *time.Time
	DailyTokenLimit int64
	TasksCreated    int64
	IdleTurns       int
	FailedTurns     int
	// Notice is the last text for the operator (a question, or why the
	// mission waits); empty once the mission has read a later message of theirs. NoticeSentAt stays nil until it was sent.
	Notice       string
	NoticeSentAt *time.Time
	// NoticeType is the switch the notice was stored under, or MissionNoticeOff.
	NoticeType string
	// LimitNoticeDay is the UTC day the operator was told about the limit.
	LimitNoticeDay string
	// Summary stands in the model's context for the messages up to SummarySeq.
	// SummaryFailures counts the attempts at a new one that failed in a row.
	Summary         string
	SummarySeq      int64
	SummaryFailures int
	// ReportMode says how the mission's reports reach the operator.
	ReportMode string
	// NotifyNeeds, NotifyJobs and NotifyStatus say which other messages are sent
	// to the operator (GitHub #1377; design 10.29).
	NotifyNeeds, NotifyJobs, NotifyStatus bool
	CreatedBy                             string
	CreatedAt                             time.Time
	UpdatedAt                             time.Time
}

// Fingerprint names what an operator can edit: a form carries it, and an edit
// made from other values is refused (MissionEdit.Was). The switches are not in
// it: they are saved at a click, beside texts that are still being typed.
func (m *Mission) Fingerprint() string { return markOf(m.Charter, m.Model, m.DailyTokenLimit) }

// SwitchMark names the switches for the messages, for MissionEdit.WasSwitches.
func (m *Mission) SwitchMark() string {
	return markOf(m.ReportMode, m.NotifyNeeds, m.NotifyJobs, m.NotifyStatus)
}

func markOf(values ...any) string {
	raw, _ := json.Marshal(values) // strings, numbers and booleans always marshal
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// What a stored notice is, by the switch that sends it.
const (
	MissionNoticeNeeds  = "needs"
	MissionNoticeStatus = "status"
	MissionNoticeOff    = "off" // the operator wanted no message
)

// MissionNotify is a choice of switches; nil keeps one, or takes its default at
// a start.
type MissionNotify struct {
	NeedsYou   *bool `json:"needsYou,omitempty"`
	JobResults *bool `json:"jobResults,omitempty"`
	Status     *bool `json:"status,omitempty"`
}

// MissionUsage is what one task of a mission cost, or its own turns when TaskID
// is empty. NotionalUSD is what a self-hosted model would have cost; nobody
// bills it.
type MissionUsage struct {
	TaskID                 string
	BilledUSD, NotionalUSD float64
}

// How the reports of a mission reach the operator (GitHub #1348; design 10.23).
const (
	MissionReportsEach  = "each"  // at once
	MissionReportsDaily = "daily" // one summary a day
	MissionReportsNone  = "none"  // only on the mission's page
)

// What became of one report, or of the message about a job's end.
const (
	MissionReportWaiting = "waiting"
	MissionReportSent    = "sent"
	MissionReportOff     = "off" // the operator wanted no message
)

// MissionReport is something a mission told the operator without waiting.
type MissionReport struct {
	ID        int64
	MissionID string
	// Hash names the text; a mission reports one hash once.
	Hash, Body string
	// Outside: the text may repeat text from an outside source.
	Outside bool
	// MessageSeq is the stored answer that made the report.
	MessageSeq int64
	Delivery   string
	CreatedAt  time.Time
}

// Mission event kinds.
const (
	// MissionEventTask: a task the mission created ended or waits for a person.
	MissionEventTask = "task"
	// MissionEventOperator: the operator wrote to the mission. Only the
	// authenticated operator route writes this kind.
	MissionEventOperator = "operator"
)

// MissionEvent is one row of the inbox.
type MissionEvent struct {
	ID        int64
	MissionID string
	Kind      string
	// Reference names the occurrence; unique with the mission and the kind.
	Reference  string
	TaskID     string
	TaskStatus TaskStatus
	Text       string
	CreatedAt  time.Time
	// ConsumedTurn is the turn that put the event in the transcript.
	ConsumedTurn *int64
}

// Mission message kinds: who a stored message is from.
const (
	MissionMessageOperator  = "operator"
	MissionMessageEvent     = "event"
	MissionMessageAssistant = "assistant"
	MissionMessageTool      = "tool"
	// MissionMessageJudge repeats the operator's own words, found by the judge
	// of mode judge (GitHub #1288). It is not a message of the operator.
	MissionMessageJudge = "judge"
)

// MissionMessage is one stored message of the transcript, append only.
type MissionMessage struct {
	Seq     int64
	TurnNo  int64
	Kind    string
	Content string
	// ToolCalls is the JSON of an assistant message's tool calls.
	ToolCalls  string
	ToolCallID string
	CreatedAt  time.Time
	// Sources is the outside text the message brought. It is stored with the
	// message and counts for the mission, not for the message; Messages does
	// not return it.
	Sources []MissionSource
}

// MissionSource is one set of outside sources a mission has read (design
// 10.16), in the form a tainted step has: internal/taintlineage makes it.
type MissionSource struct {
	// Hash names the set with its severity; one uncleared row exists for each.
	Hash           string
	RequiresReview bool
	// Sources is a taintlineage.SourcesBlob; nil when the step it came from
	// recorded none.
	Sources []byte
}

// MissionFailedEventDelay is how long a task's failure waits before its mission
// hears of it. A task that used up its steps is FAILED first and gets its
// continuation right after, in the same executor call; a mission that woke in
// between would start the work again.
const MissionFailedEventDelay = 30 * time.Second

// ContinuationKeyPrefix and a task's id make the idempotency key of the
// continuation of that task (GitHub #1122).
const ContinuationKeyPrefix = "checkpoint-of:"

// CleanText drops what Postgres does not store in a text column: bytes that
// are not UTF-8, and NUL. SQLite stores both.
func CleanText(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

// MissionTurnEnd is what the end of a turn stores, in one transaction.
type MissionTurnEnd struct {
	Messages    []MissionMessage
	Status      MissionStatus
	NextWakeAt  *time.Time
	NotBefore   *time.Time
	IdleTurns   int
	FailedTurns int
	// Notice, when not empty, is a new text for the operator, not yet sent.
	// It is of the type MissionNoticeNeeds when the mission then waits for the
	// operator, else MissionNoticeStatus. With FailedTurns it says why the turn
	// failed; it is never sent and goes when the failure no longer holds.
	Notice string
	// LimitNoticeDay, when not empty, records the day of a limit notice. An end
	// without NotBefore clears the stored one: the mission is not asleep.
	LimitNoticeDay string
}

// MissionEdit is what an operator changes on a mission; nil keeps a value.
type MissionEdit struct {
	Charter         *string `json:"charter,omitempty"`
	Model           *string `json:"model,omitempty"`
	DailyTokenLimit *int64  `json:"daily_token_limit,omitempty"`
	ReportMode      *string `json:"report_mode,omitempty"`
	// Notify is written to the audit under the names of the API.
	Notify MissionNotify `json:"notify,omitzero"`
	// Notice is what the mission is told; empty tells it nothing and does not
	// wake it.
	Notice string `json:"-"`
	// Was, when set, is the Fingerprint of the mission the edit was made from.
	Was string `json:"-"`
	// WasSwitches, when set, is the SwitchMark the edit was made from.
	WasSwitches string `json:"-"`
}

// MissionRepository stores missions. Methods that take a turn write nothing
// and return ErrMissionFenced when that turn no longer holds the mission.
type MissionRepository interface {
	Create(ctx context.Context, m *Mission) error
	Get(ctx context.Context, id string) (*Mission, error)
	// List returns a project's missions, newest first.
	List(ctx context.Context, projectID string) ([]*Mission, error)
	// ListAll returns the missions of every project, newest first.
	ListAll(ctx context.Context) ([]*Mission, error)

	// ClaimDue takes the longest waiting due mission for one turn: it raises
	// the turn number and sets the lease. ErrNotFound when none is due.
	ClaimDue(ctx context.Context, now, leaseUntil time.Time) (*Mission, error)
	RenewLease(ctx context.Context, id string, turn int64, until time.Time) error
	// Append stores messages of the turn and marks the events they came from
	// consumed, in one transaction.
	Append(ctx context.Context, id string, turn int64, msgs []MissionMessage, consumed []int64) error
	// EndTurn stores the end of the turn. Unless end.NotBefore holds the mission
	// back, the texts from chats that a turn has read are answered with it.
	EndTurn(ctx context.Context, id string, turn int64, end MissionTurnEnd) error

	Messages(ctx context.Context, id string) ([]MissionMessage, error)
	// StoreSummary replaces the summary, the number it covers and the count of
	// failures in one write; SummaryFailed counts one more. Both belong to the
	// turn (ErrMissionFenced).
	StoreSummary(ctx context.Context, id string, turn int64, summary string, upTo int64) error
	SummaryFailed(ctx context.Context, id string, turn int64) error
	// Sources lists what the mission has read since it started or was last
	// cleared. A task its turn creates gets a copy (tasks.Create).
	Sources(ctx context.Context, id string) ([]MissionSource, error)
	// AddReport stores a report of the turn, at most dailyMax a UTC day
	// (ErrMissionReportCap). When the mission has reported the same hash before,
	// it stores nothing and returns that report.
	AddReport(ctx context.Context, turn int64, report MissionReport, dailyMax int) (before *MissionReport, err error)
	// Reports returns the newest reports of a mission, the newest first.
	Reports(ctx context.Context, id string, limit int) ([]MissionReport, error)
	// WaitingReports returns the reports since a time that still have to be sent,
	// by mission, the oldest first. A stopped mission has none.
	WaitingReports(ctx context.Context, since time.Time) ([]MissionReport, error)
	MarkReportsSent(ctx context.Context, ids []int64) error
	// Edit changes what the edit names, puts its Notice in the inbox as the
	// operator's message and ends a sleep, so the mission's next turn runs under
	// it. Without a Notice the mission is neither told nor woken. entry, with both states, is written in the same transaction. It
	// returns ErrMissionStopped for a stopped mission, and ErrMissionChanged
	// when edit.Was or edit.WasSwitches names other values than the stored ones.
	// A type of message that is switched off is not sent any more, also not what
	// waits already.
	Edit(ctx context.Context, id string, edit MissionEdit, at time.Time, entry *AdminAuditEntry) error
	// ClearSources marks those as cleared by entry's principal and returns them.
	// entry, with the cleared rows as its Before, is written in the same
	// transaction: a clear without its audit record does not happen. Nothing
	// to clear writes nothing.
	ClearSources(ctx context.Context, id string, at time.Time, entry *AdminAuditEntry) ([]MissionSource, error)
	// TaskTreeSources returns the tainted steps and the inherited sources of
	// the whole tree of each named task of the project: its ancestors and
	// every task below them, in another project too (a handed-over task). An id that names no task adds nothing.
	TaskTreeSources(ctx context.Context, projectID string, taskIDs []string) ([]TaintedStepRow, error)
	// SourcesBelow returns the same of one task and every task below it, and
	// nothing of its ancestors or siblings (GitHub #1308).
	SourcesBelow(ctx context.Context, taskID string) ([]TaintedStepRow, error)
	// SubtaskSources returns what every task below this one has read, also in a
	// step that never ended. A fork and a project the task created are not
	// below it (GitHub #1311; taint-lineage design 20.3).
	SubtaskSources(ctx context.Context, taskID string) ([]TaintedStepRow, error)
	// InheritSources gives a task sources that count as its own; one it has
	// already is left as it is.
	InheritSources(ctx context.Context, taskID string, sources []MissionSource) error
	PendingEvents(ctx context.Context, id string) ([]MissionEvent, error)
	// AddOperatorMessage puts the operator's words in the inbox;
	// ErrMissionStopped when the mission is stopped.
	AddOperatorMessage(ctx context.Context, id, text string, at time.Time) error

	// Pause and Stop fence a running turn. Each reports whether the status
	// changed; a stopped mission stays stopped.
	Pause(ctx context.Context, id string, at time.Time) (bool, error)
	Resume(ctx context.Context, id string, at time.Time) (bool, error)
	// EndLimitSleep makes a mission due that sleeps at a limit. It leaves every
	// other mission as it is, also one that pauses after a failed turn.
	EndLimitSleep(ctx context.Context, id string, at time.Time) error
	Stop(ctx context.Context, id string, at time.Time) (bool, error)
	// StoppedOpenTasks lists the tasks of stopped missions that have not
	// ended: what a stop still has to cancel.
	StoppedOpenTasks(ctx context.Context) ([]string, error)

	// WaitingJobResults returns the ends of tasks since a time that the operator
	// still has to be told, by mission, the oldest first. A stopped mission has
	// none. MarkJobResults stores what became of them.
	WaitingJobResults(ctx context.Context, since time.Time) ([]MissionEvent, error)
	MarkJobResults(ctx context.Context, ids []int64, delivery string) error

	// UnsentNotices lists missions whose notice was stored, is to be sent and was
	// not sent.
	UnsentNotices(ctx context.Context) ([]*Mission, error)
	MarkNoticeSent(ctx context.Context, id, notice string, at time.Time) error

	// TokensToday sums the ledger since the start of now's UTC day: the
	// mission's own turns and every task that carries its id.
	TokensToday(ctx context.Context, id string, now time.Time) (int64, error)
	// Usage returns what the mission cost since it started, one row for each
	// task that carries its id and one for its own turns.
	Usage(ctx context.Context, id string) ([]MissionUsage, error)
	// CheckDailyLimit returns ErrMissionDailyLimit when that sum has reached
	// the mission's limit.
	CheckDailyLimit(ctx context.Context, id string, now time.Time) error

	// Chats that talk to a mission (mission_chats.go).

	// BindChat replaces what the chat was bound to; UnbindChat reports whether
	// it was bound; BoundChat returns ErrNotFound when it is not.
	BindChat(ctx context.Context, c MissionChat) error
	UnbindChat(ctx context.Context, channel, sessionID string) (bool, error)
	BoundChat(ctx context.Context, channel, sessionID string) (*MissionChat, error)

	RememberChatMessage(ctx context.Context, m MissionChatMessage) error
	// ChatMessage returns ErrNotFound when no mission sent the message.
	ChatMessage(ctx context.Context, channel, chat, messageID string) (*MissionChatMessage, error)
	// QuestionShown reports whether the chat got a message with this question
	// since then.
	QuestionShown(ctx context.Context, missionID, channel, chat, question string, since time.Time) (bool, error)

	// AddChatMessage is AddOperatorMessage for a text from a chat: the event
	// and the reply it is owed are one transaction. added is false when the
	// same reference is there already, and then nothing is stored.
	AddChatMessage(ctx context.Context, text string, from MissionChatReply) (added bool, err error)
	// OpenChatReplies returns what is ready and not delivered, and what waits
	// and was not told why, neither older than since. A stopped mission has none.
	OpenChatReplies(ctx context.Context, since time.Time) ([]MissionChatReply, error)
	MarkChatRepliesDelivered(ctx context.Context, ids []int64, at time.Time) error
	MarkChatReplyTold(ctx context.Context, id int64) error
}
