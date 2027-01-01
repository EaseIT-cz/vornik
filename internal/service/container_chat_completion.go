package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/chatorigin"
	"vornik.io/vornik/internal/chatview"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/report"
	"vornik.io/vornik/internal/taskcred"
	"vornik.io/vornik/internal/taskstatus"
	"vornik.io/vornik/internal/textutil"
	"vornik.io/vornik/internal/webchat"
)

// CUSTOMER REPORT 2026-07-30, remote installation: "vornik said on Slack it would
// schedule a job, then nothing happened; when asked the status of the job it didn't know
// anything about it."
//
// The promise was real — the task was created — but nothing ever reported back. Only
// telegram and, then, email (each with its own followup map) implemented
// executor.CompletionNotifier. A task created from Slack registered nowhere, so no
// channel was told it finished, on any code path.
//
// Two properties the existing per-channel notifiers do NOT have, and which the report
// specifically calls for:
//
//   - DURABLE. Both existing maps live in memory, so a restart between "scheduled" and
//     "finished" loses the link silently. The operator said to assume a restart. This
//     resolves the destination from the DATABASE every time
//     (task.ChatTurnID → chat_audit_log → channel + session, via internal/chatorigin,
//     the same primitive the steering notifier already uses), so a restart changes
//     nothing.
//   - FIRES WITHOUT await_completion. The per-channel followups are registered only when
//     create_task asked for auto-resume. Someone who says "schedule this" and nothing
//     more gets no registration and therefore no word back — which is most of the time.
//
// It announces rather than resuming: a plain message costs no LLM turn, arrives
// immediately, and names the task and its UI page. Auto-resume, where a channel has it,
// stays that channel's business.
type chatCompletionNotifier struct {
	audit    chatorigin.ChatAuditLookup
	tasks    chatorigin.TaskGetter
	resolver chatorigin.ChannelResolver
	baseURL  string
	enabled  bool

	// channels bounds which resolved channel names this notifier speaks for.
	// Telegram announces completion through its own auto-resume path, so
	// firing here as well would report every task twice. Responsibility is therefore an
	// explicit allowlist, not "whatever resolves" — a channel that grows its own
	// notifier must be removed from here in the same change.
	channels map[string]bool

	// disclosure applies the Art 50 notice to the push (design §11.4, GitHub
	// #342). Nil discloses with the compiled defaults.
	disclosure *aidisclosure.Service

	// taskTextScrub scrubs the notice's error and status text for a session
	// that is not an operator audience (process-spawn-law design, "Amendment
	// 2026-10-24 (#497)"); nil withholds every line.
	taskTextScrub report.LineScrubber

	logger zerolog.Logger

	// credentials and children read the values a task issued for the person;
	// a direct message carries them (GitHub #1383). Nil: no notice has them.
	credentials persistence.TaskCredentialRepository
	children    taskcred.Children

	// webChat returns the UI's web chat notice sink, nil until the UI server
	// exists (web-chat-design.md §5, GitHub #771). Web chat registers no
	// channel with the resolver, so its notices go here instead.
	webChat func() webChatNoticeSink

	// The executor calls NotifyTaskCompleted TWICE for a COMPLETED task (lead_handoff
	// plus the terminal transition — see internal/telegram/forum.go's note on the same
	// hazard), so dedup is required rather than defensive.
	mu   sync.Mutex
	sent map[string]time.Time
	// ends says whether a task was retried since its end was told: the end of
	// the retry is told too, however soon it comes (#1520). Nil: never.
	ends persistence.TaskEndNoticeRepository
}

// completionDedupWindow bounds the dedup map's memory. Far longer than the gap between
// the executor's two calls, far shorter than any sane task lifetime.
const completionDedupWindow = 10 * time.Minute

func newChatCompletionNotifier(
	audit chatorigin.ChatAuditLookup,
	tasks chatorigin.TaskGetter,
	resolver chatorigin.ChannelResolver,
	baseURL string,
	enabled bool,
	channels map[string]bool,
	logger zerolog.Logger,
) *chatCompletionNotifier {
	return &chatCompletionNotifier{
		audit:    audit,
		tasks:    tasks,
		resolver: resolver,
		baseURL:  strings.TrimRight(baseURL, "/"),
		enabled:  enabled,
		channels: channels,
		logger:   logger,
		sent:     map[string]time.Time{},
	}
}

// NotifyTaskCompleted implements executor.CompletionNotifier.
//
// Best-effort throughout: every failure path returns quietly. This runs on the
// executor's terminal transition, and a task must reach COMPLETED even when nobody can
// be told about it.
func (n *chatCompletionNotifier) NotifyTaskCompleted(
	ctx context.Context,
	task *persistence.Task,
	success bool,
	message string,
) {
	if n == nil || !n.enabled || task == nil || task.ID == "" {
		return
	}
	if n.alreadySent(task.ID) && !n.retriedSinceTold(ctx, task.ID) {
		return
	}

	// DB-backed resolution, which is what makes this survive a restart.
	origin, ok := chatorigin.Resolve(ctx, task, n.tasks, n.audit, n.resolver)
	if !ok && origin.Reason == chatorigin.ReasonChannelUnavailable && origin.ChannelName == webchat.ChannelName {
		n.notifyWebChat(ctx, task, success, message, origin.SessionID)
		return
	}
	if !ok {
		// API / autonomy / A2A tasks have no chat origin. Not an error — there is
		// simply nobody to tell.
		return
	}
	if !n.channels[origin.ChannelName] {
		// A channel that announces completion itself. Staying quiet here is what keeps
		// a task from being reported twice.
		return
	}

	n.markSent(task.ID)
	if !conversation.MayStillRead(origin.Channel, origin.SessionID, origin.AuditRow.UserID, task.ProjectID) {
		n.logger.Info().Str("task_id", task.ID).Str("channel", origin.ChannelName).
			Msg("chat completion notice: the person may not read the task's project now; nothing is sent")
		return
	}
	// The session's view (#497 L3): raw only when the channel says the
	// session's audience is one admin-linked principal.
	view := chatview.ForSession(ctx, origin.Channel, origin.SessionID, n.taskTextScrub)
	text := n.composeText(origin.ChannelName, task, success, message, view)
	credentials := ""
	if success {
		credentials = n.credentialsText(ctx, origin, task)
	}
	// Art 50: a push outside ChannelReceiver takes the shared disclosure path —
	// footer on email, notice-first on Slack (design §11.4, GitHub #342).
	msg := conversation.ChannelMessage{
		Source:    origin.ChannelName,
		SessionID: origin.SessionID,
		Text:      text + credentials,
		// SpeakerID empty: this is the daemon speaking, not a person.
	}
	// The person who asked, not any participant of the thread.
	if to := chatorigin.EmailAddrFromUserID(origin.AuditRow.UserID); origin.ChannelName == "email" && to != "" {
		msg.ChannelSpecific = map[string]string{"to": to}
	}
	if credentials != "" {
		// A value to copy is no use when it is read aloud.
		msg.ChannelSpecific = map[string]string{conversation.ChannelSpecificTextOnly: "true"}
	}
	msg.NameTask(task.ID)
	if _, err := conversation.SendDisclosed(ctx, n.disclosure, origin.Channel, msg, true); err != nil {
		n.logger.Warn().
			Err(err).
			Str("task_id", task.ID).
			Str("channel", origin.ChannelName).
			Str("session_id", origin.SessionID).
			Msg("chat completion notice could not be delivered")
		return
	}
	n.logger.Info().
		Str("task_id", task.ID).
		Str("channel", origin.ChannelName).
		Str("session_id", origin.SessionID).
		Bool("success", success).
		Msg("chat completion notice delivered to the originating session")
}

// directMessages is a channel that knows which of its sessions one person
// reads (GitHub #518).
type directMessages interface {
	PrivateSession(sessionID string) bool
}

// credentialsText is the notice's part about the values the task issued. A
// Slack direct message gets the values. Any other Slack conversation is told
// that there are some and that the task page has them (GitHub #518). Other
// channels get nothing.
func (n *chatCompletionNotifier) credentialsText(ctx context.Context, origin chatorigin.Result, task *persistence.Task) string {
	ch, ok := origin.Channel.(directMessages)
	if !ok || n.credentials == nil {
		return ""
	}
	creds, err := taskcred.ForTask(ctx, n.credentials, n.children, task)
	if err != nil {
		n.logger.Warn().Err(err).Str("task_id", task.ID).Msg("chat completion notice: failed to load task credentials")
	}
	if len(creds) == 0 {
		return ""
	}
	if !ch.PrivateSession(origin.SessionID) {
		return "\n\n🔑 An access credential was issued for this task. It is not shown in a channel: open the task page."
	}
	return taskcred.Section(creds)
}

// webChatNoticeSink is what *ui.Server implements for web chat notices: it
// stores the notice in the chat history the key names (web-chat-design.md §5
// N3, N4).
type webChatNoticeSink interface {
	DeliverWebChatNotice(ctx context.Context, historyKey, text string) error
}

// notifyWebChat hands a web chat task's notice to the UI (§5 N1). The session
// is the history key; its view follows the key, as the page's does (#480
// J4): raw for the operator view, scrubbed for a member's.
func (n *chatCompletionNotifier) notifyWebChat(ctx context.Context, task *persistence.Task, success bool, message, historyKey string) {
	if n.webChat == nil {
		return
	}
	sink := n.webChat()
	if sink == nil {
		return
	}
	view := chatview.View(webchat.OperatorHistory(historyKey), n.taskTextScrub)
	err := sink.DeliverWebChatNotice(ctx, historyKey, n.composeText(webchat.ChannelName, task, success, message, view))
	// Marked sent after the write, so a transient store failure is retried
	// by the executor's second call (code review 2756 F1); an unknown history
	// never will be, so it is marked too.
	if err == nil || errors.Is(err, webchat.ErrUnknownSession) {
		n.markSent(task.ID)
	}
	if err != nil {
		n.logger.Warn().Err(err).Str("task_id", task.ID).Msg("chat completion notice could not be stored in the web chat")
		return
	}
	n.logger.Info().Str("task_id", task.ID).Str("channel", webchat.ChannelName).Bool("success", success).
		Msg("chat completion notice delivered to the originating web chat")
}

// composeText renders the notice.
//
// Status comes from the `success` bool rather than task.Status: the executor's in-memory
// *Task is stale when this fires (UpdateStatus writes the row, not the struct) — the
// 2026-05-21 incident recorded in telegram/bot.go's triggerFollowup.
func (n *chatCompletionNotifier) composeText(channelName string, task *persistence.Task, success bool, message string, view func(string) string) string {
	var sb strings.Builder
	if channelName == webchat.ChannelName {
		return composeWebChatText(task, success, message, view)
	}
	// Formatted for reading: an emoji carries the outcome at a glance in a busy
	// channel, and the identifiers are code-spanned so they can be copied. The TTS
	// path strips all of it — see internal/voice.ForSpeech.
	if success {
		fmt.Fprintf(&sb, ":white_check_mark: *Finished* the job you asked for — task `%s`", task.ID)
	} else {
		fmt.Fprintf(&sb, ":x: *That job did not finish* — task `%s`%s", task.ID, taskstatus.EndedNote(" (%s)", task.Status))
	}
	if task.ProjectID != "" {
		fmt.Fprintf(&sb, " in project `%s`", task.ProjectID)
	}
	sb.WriteString(".\n")

	if !success && task.LastError != nil && strings.TrimSpace(*task.LastError) != "" {
		fmt.Fprintf(&sb, "*Error:* %s\n", truncateForChat(view(*task.LastError), 800))
	}
	if strings.TrimSpace(message) != "" {
		fmt.Fprintf(&sb, "*Last status:* %s\n", truncateForChat(view(message), 500))
	}
	// The link is the point: it is how someone reads the result without asking again.
	// Rendered as a hyperlink on words rather than pasted raw — a task URL is long and
	// a channel full of them is unreadable (operator, 2026-07-30).
	if n.baseURL != "" && task.ProjectID != "" {
		// /ui/tasks/<id> is the task page; /ui/projects/<p>/tasks/<id> is not served
		// (issue #57).
		url := fmt.Sprintf("%s/ui/tasks/%s", n.baseURL, task.ID)
		fmt.Fprintf(&sb, "%s\n", conversation.Link(channelName, url, "open the task"))
	}
	sb.WriteString("\n_Ask me about it and I can summarise the result._")
	return sb.String()
}

// composeWebChatText is the notice in the web chat's markdown (§5 N2): the
// page renders it with goldmark, so Slack's emoji codes and single-asterisk
// bold would show raw. The link is relative: the page is same-origin.
func composeWebChatText(task *persistence.Task, success bool, message string, view func(string) string) string {
	var sb strings.Builder
	if success {
		fmt.Fprintf(&sb, "✅ **Finished** the job you asked for: task `%s`", task.ID)
	} else {
		fmt.Fprintf(&sb, "❌ **That job did not finish**: task `%s`%s", task.ID, taskstatus.EndedNote(" (%s)", task.Status))
	}
	if task.ProjectID != "" {
		fmt.Fprintf(&sb, " in project `%s`", task.ProjectID)
	}
	sb.WriteString(".\n\n")
	if !success && task.LastError != nil && strings.TrimSpace(*task.LastError) != "" {
		fmt.Fprintf(&sb, "**Error:** %s\n\n", truncateForChat(view(*task.LastError), 800))
	}
	if strings.TrimSpace(message) != "" {
		fmt.Fprintf(&sb, "**Last status:** %s\n\n", truncateForChat(view(message), 500))
	}
	fmt.Fprintf(&sb, "%s\n\n", conversation.Link(webchat.ChannelName, "/ui/tasks/"+task.ID, "Open the task"))
	sb.WriteString("Ask me about it and I can summarise the result.")
	return sb.String()
}

func truncateForChat(s string, limit int) string {
	s = strings.TrimSpace(s)
	if len(s) <= limit {
		return s
	}
	return textutil.TruncateBytes(s, limit) + "…"
}

func (n *chatCompletionNotifier) alreadySent(taskID string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	_, seen := n.sent[taskID]
	return seen
}

func (n *chatCompletionNotifier) retriedSinceTold(ctx context.Context, taskID string) bool {
	if n.ends == nil {
		return false
	}
	again, err := n.ends.RetriedSinceTold(ctx, taskID)
	if err != nil {
		n.logger.Warn().Err(err).Str("task_id", taskID).Msg("chat completion notice: whether the task was retried could not be read; its end is not told again")
	}
	return again
}

func (n *chatCompletionNotifier) markSent(taskID string) {
	now := time.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, at := range n.sent {
		if now.Sub(at) > completionDedupWindow {
			delete(n.sent, id)
		}
	}
	n.sent[taskID] = now
}

// Compile-time guard: this satisfies the executor's contract.
var _ executor.CompletionNotifier = (*chatCompletionNotifier)(nil)

// chatCompletionSink builds the durable "your job finished" notifier. Returns nil when
// the chat-audit repo isn't wired, since resolution is entirely DB-backed and there is
// nothing to resolve without it — same precondition as steeringNotifier.
//
// Gated by SteeringNotificationsEnabled: it is the same class of daemon-initiated
// outbound to a person's chat session, and an operator who turned those off did not mean
// "except for completions".
// chatCompletionEnabled reports whether chatCompletionSink builds a notifier:
// the chat audit is wired and steering notifications are on. The web chat
// tells the dispatcher it can report back only then (web-chat-design.md §5 N8).
func (c *Container) chatCompletionEnabled() bool {
	return c != nil && c.repos != nil && c.repos.ChatAudit != nil && c.Config != nil && c.Config.SteeringNotificationsEnabled
}

func (c *Container) chatCompletionSink() executor.CompletionNotifier {
	if !c.chatCompletionEnabled() {
		return nil
	}
	baseURL := ""
	enabled := false
	if c.Config != nil {
		baseURL = c.Config.PublicOrigin()
		enabled = c.Config.SteeringNotificationsEnabled
	}
	if !enabled {
		return nil
	}
	n := newChatCompletionNotifier(
		c.repos.ChatAudit,
		c.steeringTaskGetter(),
		&containerChannelResolver{c: c},
		baseURL,
		true,
		// Slack and email. Telegram still announces completion through its own
		// auto-resume followup; adding it here would report every task twice.
		// When it migrates, remove its notifier in the SAME change rather than
		// listing it here as well.
		//
		// Email moved here 2026-08-05. Its own notifier was in-memory and gated
		// on await_completion, so a task scheduled without that flag — or one
		// whose daemon restarted mid-flight — reported nothing at all: the same
		// customer-visible break already fixed for Slack. Worse, its resume was
		// composed by feeding a synthetic turn back through the dispatcher,
		// which needs an LLM call. The 2026-07-30 incident is the proof: the
		// resume fired and died with "LLM call failed: context deadline
		// exceeded", so the message announcing the breakage was itself broken by
		// the breakage. This path sends a plain composed notice with no LLM turn
		// and resolves the origin from the DB, which is what makes it survive
		// both a restart and a degraded model.
		chatCompletionChannels,
		c.Logger.With().Str("component", "chat-completion").Logger(),
	)
	n.disclosure = c.AIDisclosure
	n.ends = c.repos.TaskEndNotices
	n.taskTextScrub = c.taskTextScrubber()
	n.credentials = c.sealedTaskCredentials()
	if c.repos.Tasks != nil {
		n.children = c.repos.Tasks
	}
	// Web chat's notices go to the UI server once it exists (§5 N1).
	n.webChat = func() webChatNoticeSink {
		if s := c.uiServer.Load(); s != nil {
			return s
		}
		return nil
	}
	return n
}

// chatCompletionChannels are the channels the chat-completion notifier speaks
// for (see newChatCompletionNotifier's comments for why Telegram is not one).
// Slack and email implement conversation.LaterDeliveryChannel as true;
// Telegram does too, but announces through its own follow-up path, so it is
// not listed here. TestLaterDelivery_MatchesTheDeliveryPaths_WebChat pins
// both sets.
var chatCompletionChannels = map[string]bool{"slack": true, "email": true}
