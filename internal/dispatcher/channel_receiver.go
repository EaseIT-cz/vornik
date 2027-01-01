package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/ctxerr"
	"vornik.io/vornik/internal/mediakind"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// ChannelReceiver translates an inbound conversation.ChannelMessage
// into a dispatcher invocation and routes the reply back through the
// originating Channel. Implements conversation.Receiver.
//
// Slice 3 of the ConversationChannel rollout: with this in place,
// future channel implementations (GitHub App, Slack, email) become
// pure translation layers — they call Receiver.Receive and never
// touch the dispatcher / persistence / scheduler directly.
//
// See https://docs.vornik.io
type ChannelReceiver struct {
	// Channel is the originating Channel — every reply this receiver
	// produces is sent back via Channel.Send or, when the Channel
	// also satisfies conversation.StreamingChannel, via
	// StreamingSend.
	Channel conversation.Channel

	// Agent runs the LLM tool-calling loop. *dispatcher.Agent
	// satisfies the Doer interface; tests supply stubs.
	Agent Doer

	// Sessions resolves per-channel conversation state (history,
	// active project, allowed-projects scope, lead system prompt) and
	// persists the post-turn updates. One implementation per channel
	// implementation; nil disables session persistence entirely
	// (each turn runs against an empty history — useful for tests).
	Sessions SessionStore

	// ResultPostprocessor optionally rewrites final Result.Text before
	// it reaches the user. Channels use it to attach channel-specific
	// affordances that don't belong in the dispatcher's reply itself —
	// Telegram's output-guard footer is the motivating case. Nil leaves
	// Result.Text untouched (the GitHub channel's default). Streaming
	// flows emit raw deltas while the model is running, then append any
	// missing postprocessed suffix before closing the stream.
	ResultPostprocessor func(Result) string

	// Disclosure enforces EU AI Act Art 50(1): the human must be told they
	// are interacting with an AI system, at the latest at the first
	// interaction of a session.
	//
	// This lives on the receiver rather than in each channel because every
	// channel funnels through Receive — one chokepoint means a channel
	// added later cannot forget to disclose. Nil disables the behaviour and
	// exists only so pre-existing construction sites keep compiling; a
	// production wiring that leaves it nil is non-conforming.
	//
	// Design: https://docs.vornik.io
	Disclosure *aidisclosure.Service

	// DisclosureMetrics observes serve/failure counts. Nil is fine.
	DisclosureMetrics DisclosureObserver

	// Media governs whether this receiver may attach media to the
	// dispatcher's own turn, and how much. Nil disables inline media
	// entirely — every media attachment then hands over to a specialist,
	// which is the pre-existing behaviour and the safe default.
	//
	// see LLD § https://docs.vornik.io §4.3
	Media *MediaSight

	// MemoryWriteConfirmations is the acknowledgement side of the shared-scope
	// memory-write two-step (chat memory-write design §5.3.2 step 2, §5.6). When
	// a human-originated inbound turn whose ENTIRE text is a share-acknowledgement
	// phrase arrives, and a pending unacknowledged confirmation exists for this
	// (channel, session), the receiver stamps acknowledged_at here — BEFORE the
	// dispatcher runs. The tool (ToolExecutor.remember) then reads that stamp on
	// the next remember() call to authorize the write.
	//
	// This is the whole reason the acknowledgement is unforgeable: it is derived
	// from an inbound turn carrying a human SpeakerID, never from a tool argument
	// the model authors (contrast internal/chat/parser.go:186). Nil disables the
	// hook — a shared-scope write then never advances past PROPOSED.
	MemoryWriteConfirmations persistence.ChatMemoryWriteConfirmationRepository

	// TurnTimeout bounds a whole turn when the caller's context carries no
	// deadline of its own (the email poll loop, the GitHub webhook). Zero
	// means DefaultChannelTurnTimeout. A caller context that already has a
	// deadline (UI, Telegram, Slack) is left alone. Outcome-quality LLD §S5
	// #5, GitHub #142.
	TurnTimeout time.Duration

	// OperatorView decides, per inbound turn, whether the turn's audience is
	// one admin-linked principal alone, which is the only case in which the
	// task tools hand the model a task's stored error text raw
	// (process-spawn-law design, "Amendment 2026-10-21 (#480)", J3 and J4).
	// The channel sets it from its own authority: the UI from the request's
	// admin-class answer, Telegram and Slack from chatauth.Decision.AdminLinked
	// plus a private-chat or DM check. Never from msg.ChannelSpecific. Nil
	// means false: every turn reads the scrubbed view (e-mail, GitHub).
	OperatorView func(ctx context.Context, msg conversation.ChannelMessage) bool

	// TaskPrincipal attributes the inbound turn for the tasks it creates
	// (GitHub #499, operator decision A19): the channel's own identity check
	// decides, never message text. Nil, or "", leaves those tasks
	// unattributed, which memory verification does not trust.
	TaskPrincipal func(ctx context.Context, msg conversation.ChannelMessage) string
	// AuditUser fills Request.AuditUser. Nil: the speaker names the person.
	AuditUser func(ctx context.Context, msg conversation.ChannelMessage) string

	// MissionTalk takes a message that is for a mission before the agent sees
	// it (GitHub #1378; missions design 10.30). Nil means never. Telegram leaves
	// it nil and asks earlier, before its queue of turns.
	MissionTalk conversation.MissionTalk

	// TaskReplies takes a message in a thread about a task, after the missions
	// (GitHub #1382). Nil means never. Telegram has a reply gesture and asks
	// earlier, in the bot.
	TaskReplies conversation.TaskReplies
}

// DefaultChannelTurnTimeout is the turn bound for a channel that sets none
// and hands Receive a context without a deadline: 10m, the longest bound an
// existing channel already chose (Slack's eventDispatchTimeout).
const DefaultChannelTurnTimeout = 10 * time.Minute

// errChannelTurnTimeout is the cause the receiver's own turn bound records,
// so Receive can tell its own deadline from an inner call's.
var errChannelTurnTimeout = errors.New("channel turn timeout")

// DisclosureObserver receives Art 50 disclosure outcomes. Implemented by the
// metrics layer; nil-safe at every call site.
//
// A `stage="send"` failure is a conformity alarm, not merely a transport
// error — turns are being refused. A `stage="write"` failure is the quiet
// one: nothing user-visible breaks, and only the Art 99 evidence trail
// degrades, which is why it must be observable rather than logged and lost.
type DisclosureObserver interface {
	DisclosureServed(channel, cadence string)
	DisclosureFailed(channel, stage string)
}

// Doer is the narrow dispatcher contract the ChannelReceiver
// depends on. *dispatcher.Agent satisfies it; tests supply stubs to
// exercise the receiver without standing up a full Agent. The two
// methods mirror Agent.Process / Agent.ProcessStreaming verbatim so
// the receiver can swap between them based on the Channel's
// streaming capability.
type Doer interface {
	Process(ctx context.Context, req Request) Result
	ProcessStreaming(ctx context.Context, req Request, onText chat.StreamCallback) Result
}

// answerMarker is a Doer that records the instance's first assistant answer
// (GitHub #587). *Agent is one when wired WithFirstValue.
type answerMarker interface {
	MarkAnswered(ctx context.Context)
}

// SessionStore is the per-channel state surface. Each channel
// implementation provides its own — Telegram already has one
// (Bot.conversations); GitHub App / Slack /
// email build minimal ones over their inbound handler's in-memory
// maps. The interface is kept narrow so a new channel needs only
// two methods to participate.
type SessionStore interface {
	// Load returns the current session state for the given inbound
	// message. Implementations create empty state for new sessions
	// and resolve the speaker against any per-channel allowlist
	// (returning conversation.ErrSpeakerUnknown when denied). The
	// receiver surfaces ErrSpeakerUnknown without invoking the
	// dispatcher.
	Load(ctx context.Context, msg conversation.ChannelMessage) (Session, error)

	// Append records the dispatcher's reply turn into the session's
	// persistent state and trims history per the session's max-history
	// policy. The turn goes to the conversation in which it began
	// (result.Began), never to the one of result.NewProject; a store whose
	// sessions can change project starts the next turn there (GitHub #1473).
	Append(ctx context.Context, msg conversation.ChannelMessage, result Result) error
}

// Session is the channel-resolved snapshot the receiver hands to
// the dispatcher. Fields mirror the relevant subset of
// dispatcher.Request — the receiver fills in Messages with the
// user's new turn before dispatching.
type Session struct {
	// History is the conversation so far (without the inbound turn).
	// The receiver appends the new user message before invoking the
	// dispatcher.
	History []chat.Message

	// StoredText maps the text of a user message in History to the text the
	// store keeps, where the two differ: a group's store marks the messages of
	// other people for one turn (GitHub #1751). The receiver puts the original
	// back before Append.
	StoredText map[string]string

	// ActiveProject is the project_id currently /project'd into for
	// this session. Empty when no project has been selected.
	ActiveProject string

	// ProjectChoice is TurnStart.Choice as it was with ActiveProject. Zero for
	// a store whose sessions keep one project.
	ProjectChoice uint64

	// AvailableProjects is the registry snapshot used to populate
	// the dispatcher's system prompt. Nil acceptable; the dispatcher
	// renders a minimal prompt without project context.
	AvailableProjects []*registry.Project

	// AllowedProjects is the speaker's project-access scope (same
	// shape as Request.AllowedProjects): project ids, or "*" for every
	// project. Empty or nil is none.
	AllowedProjects []string

	// LeadSystemPrompt overrides the default dispatcher system
	// prompt with the project-specific lead persona when non-empty.
	LeadSystemPrompt string

	// ChatID is the legacy dispatcher.Request.ChatID — only used by
	// tools that send files back to the user. Implementations pass
	// the platform's numeric chat identifier when one exists
	// (Telegram chat_id); leave 0 for channels that lack one
	// (GitHub: comments are atomic, not file-bearing).
	ChatID int64

	// FileSender backs the dispatcher's send_artifact tool. Nil
	// disables the tool on this channel (GitHub App at least until
	// the design open question on attachments is resolved).
	FileSender FileSender

	// ContextTier signals the session's context-budget headroom —
	// PEAK / GOOD / DEGRADING / POOR — derived per channel from the
	// session's conversation token count against the channel's
	// configured budget. The dispatcher reads it on every turn:
	// DEGRADING-or-worse forces deferred tool loading regardless
	// of the catalog-size threshold. Zero-value (TierPeak) means
	// "no degradation signal" — defaults apply.
	ContextTier chat.ContextTier

	// ContextHeadroomPct is the remaining-budget percentage that
	// produced ContextTier — [0, 100]. Threaded to the dispatcher so
	// it can observe the histogram and the UI / API surface can
	// render the exact % alongside the discrete band. Zero ("no
	// signal") means the channel didn't compute a budget — same
	// effect as ContextTier=TierPeak on the metrics side.
	ContextHeadroomPct float64
}

// Receive implements conversation.Receiver. Runs the dispatcher with
// the channel's session state, routes the assistant reply back
// through Channel.Send (or StreamingSend when supported), and
// persists the updated session. A panic in the turn is its error.
func (r *ChannelReceiver) Receive(ctx context.Context, msg conversation.ChannelMessage) error {
	if r.Agent == nil {
		return errors.New("dispatcher: ChannelReceiver.Agent is nil")
	}
	if r.Channel == nil {
		return errors.New("dispatcher: ChannelReceiver.Channel is nil")
	}

	// Bound the whole turn when the caller did not (outcome-quality LLD §S5
	// #5). Built per call, so every delivery attempt gets a fresh bound.
	if _, has := ctx.Deadline(); !has {
		limit := r.TurnTimeout
		if limit <= 0 {
			limit = DefaultChannelTurnTimeout
		}
		turnCtx, cancel := context.WithTimeoutCause(ctx, limit, errChannelTurnTimeout)
		defer cancel()
		if err := conversation.Guarded(func() error { return r.receive(turnCtx, msg) }); err != nil {
			// Only this bound is the turn's deadline; an inner call that timed
			// out inside a live turn stays an ordinary error.
			if errors.Is(context.Cause(turnCtx), errChannelTurnTimeout) && ctx.Err() == nil {
				if !errors.Is(err, context.DeadlineExceeded) {
					err = fmt.Errorf("%w: %w", err, context.DeadlineExceeded)
				}
				return fmt.Errorf("%w (limit %s): %w", conversation.ErrTurnDeadline, limit, err)
			}
			return err
		}
		return nil
	}
	return conversation.Guarded(func() error { return r.receive(ctx, msg) })
}

// receive is Receive's body, run under the turn's bound.
func (r *ChannelReceiver) receive(ctx context.Context, msg conversation.ChannelMessage) error {

	// ChannelSpecific is untrusted upstream metadata that rides back to
	// the channel's Send; bound + strip it once here at ingest so every
	// channel gets the same treatment (security LLD review batch 3).
	msg.ChannelSpecific = conversation.SanitizeChannelSpecific(msg.ChannelSpecific)

	sess, err := r.loadSession(ctx, msg)
	if err != nil {
		return err
	}

	// EU AI Act Art 50(1)+(5). Served BEFORE the dispatcher runs, so the
	// human sees it before any AI-generated content rather than merely in
	// the same exchange — and so a dispatcher failure cannot leave a turn
	// where the AI spoke and the disclosure did not.
	if err := r.serveDisclosure(ctx, msg); err != nil {
		return err
	}
	if r.MissionTalk != nil && r.MissionTalk.Take(ctx, r.Channel, msg) {
		return nil
	}
	if r.TaskReplies != nil {
		about, done := r.TaskReplies.Take(ctx, r.Channel, msg)
		if done {
			return nil
		}
		msg.About = about
	}
	if q, ok := r.Channel.(conversation.QuotingChannel); ok && msg.Quoted == nil {
		msg.Quoted = q.QuotedMessage(ctx, msg)
	}

	// Media on this turn: classify each attachment, decide whether this
	// model can perceive it, and append a directive generated from the
	// branch actually taken. Pixels ride on THIS turn only — see the
	// stripInlineMedia call before Append below.
	// see LLD § https://docs.vornik.io §4.3
	outcomes := r.buildSightOutcomes(ctx, msg)
	r.observeOutcomes(outcomes)
	turnText := enrichUserContent(msg) + ReplyContext(msg) + mediaNotes(outcomes)
	userTurn := chat.Message{Role: "user", Content: turnText}
	if blocks := mediaBlocks(turnText, outcomes); blocks != nil {
		userTurn.Blocks = blocks
	}
	// Copy rather than append in place: sess.History's backing array is
	// owned by the session store, and appending into spare capacity would
	// mutate what the store still holds.
	history := make([]chat.Message, 0, len(sess.History)+1)
	history = append(history, sess.History...)
	history = append(history, userTurn)
	// OperatorID is "<source>:<speaker>" when both are present —
	// the stable per-operator key the dispatcher's profile lookup
	// uses. Empty when SpeakerID is missing (synthetic / system
	// turns) so the dispatcher skips the lookup rather than
	// building a malformed key like "telegram:" that would
	// collide across users.
	operatorID := ""
	if msg.Source != "" && msg.SpeakerID != "" {
		operatorID = msg.Source + ":" + msg.SpeakerID
	}
	// Shared-scope memory-write acknowledgement (chat memory-write design §5.3.2
	// step 2): if this human-originated turn's entire text is a share-ack phrase
	// and a pending confirmation is waiting, stamp it before the dispatcher runs,
	// so the next remember() call can authorize the write.
	r.maybeAcknowledgeMemoryWrite(ctx, msg, operatorID)
	// Channels that know their own platform identity hand it over so the
	// agent can tell the lead which address in the thread is its own.
	// Type-assert rather than widening Channel — same idiom as
	// StreamingChannel in dispatch().
	channelIdentity := ""
	if sic, ok := r.Channel.(conversation.SelfIdentifyingChannel); ok {
		channelIdentity = sic.SelfIdentity()
	}
	personText := ""
	if msg.Typed && operatorID != "" {
		personText = conversation.OwnWords(msg)
	}
	req := Request{
		ChatID:               sess.ChatID,
		ChannelIdentity:      channelIdentity,
		NoLaterDelivery:      noLaterDelivery(r.Channel),
		Messages:             history,
		Project:              sess.ActiveProject,
		Projects:             sess.AvailableProjects,
		LeadSystemPrompt:     sess.LeadSystemPrompt,
		AllowedProjects:      sess.AllowedProjects,
		FileSender:           sess.FileSender,
		ContextTier:          sess.ContextTier,
		ContextHeadroomPct:   sess.ContextHeadroomPct,
		OriginatingChannel:   r.Channel.Name(),
		OriginatingSessionID: msg.SessionID,
		OperatorID:           operatorID,
		PersonText:           personText,
		OperatorView:         r.OperatorView != nil && r.OperatorView(ctx, msg),
		TaskPrincipal:        r.taskPrincipal(ctx, msg),
		AuditUser:            r.auditUser(ctx, msg),
	}

	result := r.dispatch(ctx, msg.SessionID, req)
	if result.Err != nil {
		return result.Err
	}
	// GitHub #587 (operations-api-contract-design.md §7.2.2): an answered
	// turn on any channel is the instance's first-answer event.
	if m, ok := r.Agent.(answerMarker); ok && strings.TrimSpace(result.Text) != "" {
		m.MarkAnswered(ctx)
	}

	if r.Sessions != nil {
		// Never persist pixels. The session store writes result.Messages
		// back as the new history, so an image left in place would be
		// replayed on every subsequent turn — a permanent per-image token
		// charge (the chat layer bills image blocks at a flat figure
		// regardless of size) and a cache-prefix invalidation each turn.
		// see LLD § https://docs.vornik.io §4.3(1)
		result.Messages = stripInlineMedia(result.Messages)
		for i, m := range result.Messages {
			if original, ok := sess.StoredText[m.Content]; ok && m.Role == "user" {
				result.Messages[i].Content = original // stripInlineMedia made the copy
			}
		}
		result.Began = TurnStart{Project: sess.ActiveProject, Choice: sess.ProjectChoice}
		if err := r.Sessions.Append(ctx, msg, result); err != nil {
			return fmt.Errorf("dispatcher: session append: %w", err)
		}
	}
	return nil
}

// maybeAcknowledgeMemoryWrite stamps a pending confirmation — a shared-scope memory write, or
// (design §12) a cancel_task / retry_task — when this inbound turn is a human-originated
// acknowledgement OF THAT PROPOSAL'S KIND (chat memory-write design §5.3.2 step 2, §5.6, §12).
// No-op unless the confirmation store is wired.
//
// GUARDS (the first two before the store is touched; the scope match after the lookup):
//
//  1. isAcknowledgeableTurn — the turn carries a human SpeakerID (fails CLOSED on the empty
//     zero value, so a synthetic/system turn can never acknowledge — §5.6.4) and is not a
//     voice turn (ASR is probabilistic; §5.6.2).
//  2. isShareAcknowledgement — the ENTIRE trimmed message is one of the closed phrases, never
//     a substring. §5.6.3: a Slack file-upload caption embeds an attacker-controlled filename
//     into a Text already containing "shared", so strings.Contains would be a forgery vector.
//  3. a pending, unacknowledged confirmation exists for this (channel, session).
//
// operatorID is "<source>:<speaker>", derived exactly as the dispatcher's profile lookup does
// and exactly as ToolExecutor.remember stored it on the pending row, so Acknowledge's
// same-speaker check lines up. A store error is logged and swallowed: a failed ack must never
// break the conversation — the write simply stays PROPOSED and the human can try again.
func (r *ChannelReceiver) maybeAcknowledgeMemoryWrite(ctx context.Context, msg conversation.ChannelMessage, operatorID string) {
	if r.MemoryWriteConfirmations == nil || operatorID == "" {
		return
	}
	// Cheap guards first: only a human's typed turn that is SOME scope's phrase costs a lookup.
	if !isAcknowledgeableTurn(msg) || !isAnyAcknowledgement(msg.Text) {
		return
	}
	channel := r.Channel.Name()
	pending, err := r.MemoryWriteConfirmations.Get(ctx, channel, msg.SessionID)
	if errors.Is(err, persistence.ErrNotFound) {
		// Most messages are not acknowledgements, so most conversations have
		// no pending row. That is the common case, not a lookup failure, and
		// logging it would drown the channel log in warnings.
		return
	}
	if err != nil {
		r.logger().Warn().Err(err).Str("channel", channel).Str("session", msg.SessionID).
			Msg("dispatcher: memory-write ack: pending lookup failed")
		return
	}
	if pending == nil || pending.Acknowledged() {
		return
	}
	// The phrase must acknowledge THIS proposal's kind (design §12): one pending row per
	// conversation may be a shared write, a cancel or a retry, and "share it" must never
	// discharge a pending cancel.
	if !acknowledgementMatchesScope(msg.Text, pending.Scope) {
		return
	}
	if _, err := r.MemoryWriteConfirmations.Acknowledge(ctx, channel, msg.SessionID, operatorID, time.Now()); err != nil {
		r.logger().Warn().Err(err).Str("channel", channel).Str("session", msg.SessionID).
			Msg("dispatcher: memory-write ack: stamp failed")
	}
}

// loadSession resolves the per-channel session state. Nil
// SessionStore yields an empty Session (useful in tests). Speaker-
// rejection (ErrSpeakerUnknown) is propagated without invoking the
// dispatcher so unauthorised callers don't burn LLM budget.
func (r *ChannelReceiver) loadSession(ctx context.Context, msg conversation.ChannelMessage) (Session, error) {
	if r.Sessions == nil {
		return Session{}, nil
	}
	sess, err := r.Sessions.Load(ctx, msg)
	if err != nil {
		if errors.Is(err, conversation.ErrSpeakerUnknown) {
			return Session{}, err
		}
		return Session{}, fmt.Errorf("dispatcher: session load: %w", err)
	}
	return sess, nil
}

// dispatch runs the dispatcher and routes the reply back through
// the Channel. Branches on whether the Channel implements
// StreamingChannel; falls back to a one-shot Send on any streaming
// error so a flaky upstream never silently swallows the reply.
func (r *ChannelReceiver) dispatch(ctx context.Context, sessionID string, req Request) Result {
	sc, streaming := r.Channel.(conversation.StreamingChannel)
	if !streaming {
		result := r.Agent.Process(ctx, req)
		r.sendReply(ctx, sessionID, r.postprocess(result))
		return result
	}

	stream, err := sc.StreamingSend(ctx, sessionID)
	if err != nil {
		// StreamingSend itself failed — bypass streaming entirely.
		result := r.Agent.Process(ctx, req)
		r.sendReply(ctx, sessionID, r.postprocess(result))
		return result
	}

	var (
		streamErr    error
		streamedText string
	)
	onText := chat.StreamCallback(func(accumulated string) {
		if streamErr != nil {
			return
		}
		// chat.StreamCallback emits accumulated text; the Stream
		// interface accepts deltas. Slice by byte position: the
		// callback aggregates by string concatenation on the
		// dispatcher side, so byte-slicing matches what the dispatcher
		// considered "new". UTF-8 boundary anomalies are unlikely
		// because upstream flushes at token boundaries; if one
		// occurs the next delta self-corrects (the rune is
		// re-emitted whole in the next accumulated slice).
		if len(accumulated) <= len(streamedText) {
			return
		}
		delta := accumulated[len(streamedText):]
		if err := stream.Append(delta); err != nil {
			streamErr = err
			return
		}
		streamedText = accumulated
	})

	result := r.Agent.ProcessStreaming(ctx, req, onText)
	finalText := r.postprocess(result)
	if streamErr == nil && finalText != "" && finalText != streamedText {
		switch {
		case streamedText == "":
			if err := stream.Append(finalText); err != nil {
				streamErr = err
			} else {
				streamedText = finalText
			}
		case strings.HasPrefix(finalText, streamedText):
			if err := stream.Append(finalText[len(streamedText):]); err != nil {
				streamErr = err
			} else {
				streamedText = finalText
			}
		case result.Text != "" && strings.HasPrefix(finalText, result.Text) && strings.HasSuffix(streamedText, result.Text):
			// The model may stream text of its own before a tool call, or a
			// retry's banner may precede the final reply. Since #642 no tool
			// markers enter the stream, but the transport-visible stream can
			// still be longer than Result.Text while already containing the
			// final answer. Append only the channel postprocessor suffix
			// (for example Telegram's guard footer) instead of treating
			// the expected status-prefix difference as a failed stream and
			// sending a duplicate fallback message.
			suffix := finalText[len(result.Text):]
			if suffix != "" {
				if err := stream.Append(suffix); err != nil {
					streamErr = err
				} else {
					streamedText += suffix
				}
			}
		case result.Text != "" && !strings.Contains(streamedText, result.Text):
			// The model streamed text of its own earlier in the turn ("Let me
			// check…") and the final answer does not contain it, or arrived
			// without text deltas. Keep what was streamed and append the
			// final reply rather than replacing it with a one-shot fallback
			// that would duplicate the already-edited Telegram message.
			sep := ""
			if !strings.HasSuffix(streamedText, "\n") {
				sep = "\n\n"
			}
			if err := stream.Append(sep + finalText); err != nil {
				streamErr = err
			} else {
				streamedText += sep + finalText
			}
		}
	}

	// A FAILED TURN ENDS ITS PREVIEW WITH A NOTICE (GitHub #142 #20,
	// outcome-quality LLD §S6). The partial text, or Telegram's "…"
	// placeholder, already reached the user through onText; closing the
	// stream without a word left it looking like a finished answer. The
	// notice goes on the stream; if the stream is broken it goes out as one
	// message, on a detached context because the turn's own may be the
	// thing that ended.
	if result.Err != nil {
		notice := FailureNotice(ctx, result.Err, streamedText != "")
		sendNotice := func() {
			sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), streamFailureNoticeTimeout)
			defer cancel()
			r.sendReply(sendCtx, sessionID, strings.TrimSpace(notice))
		}
		if streamErr == nil {
			streamErr = stream.Append(notice)
		}
		if streamErr != nil {
			sendNotice()
			_, _ = stream.Close()
			return result
		}
		// A stream may buffer the append (Telegram coalesces edits), so the
		// notice is shown only once Close's final edit succeeds. If that
		// fails, send it as one message (review-20261013-383f #1).
		if _, closeErr := stream.Close(); closeErr != nil {
			sendNotice()
		}
		return result
	}

	_, closeErr := stream.Close()
	if streamErr == nil && closeErr == nil {
		return result
	}
	// What the person sees of the stream is unknown: a channel may buffer the
	// last deltas. Send the reply once more, whole, and when part of it was
	// shown say why, so that it does not read as a second answer (GitHub
	// #1326). Detached: the turn's own context may have broken the stream.
	r.logger().Warn().Errs("errors", []error{streamErr, closeErr}).Str("channel", r.Channel.Name()).Str("session", sessionID).
		Msg("dispatcher: the reply's stream broke; sending the whole reply")
	if streamedText != "" && finalText != "" {
		finalText = brokenStreamLead + finalText
	}
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), streamFailureNoticeTimeout)
	defer cancel()
	r.sendReply(sendCtx, sessionID, finalText)
	return result
}

// brokenStreamLead stands above a reply that is sent again because its stream
// broke.
const brokenStreamLead = "[The message above may be incomplete. This is the whole reply:]\n\n"

// streamFailureNoticeTimeout bounds the one-message fallback of the failure
// notice, sent on a context detached from the (possibly ended) turn.
const streamFailureNoticeTimeout = 15 * time.Second

// ErrStoppedByUser is the cancel cause of a chat turn the user ended with
// /stop (dispatcher turn-context design §8, GitHub #644).
var ErrStoppedByUser = errors.New("stopped by the user")

// FailureNotice is the line a failed turn ends with: the Telegram stream's
// last edit, and the web chat's message when nothing streamed (web chat
// design §8, #862). It says that the reply failed and why, in terms the
// user can act on, and never quotes the raw error (which can carry upstream
// bodies; the log has it). partial says whether text was already shown
// above it.
//
// The cause comes from ctxerr.Classify on the turn's context: a finished
// context means the turn itself ran out of time or was cancelled; a timeout
// on a live context was one model call.
func FailureNotice(ctx context.Context, err error, partial bool) string {
	// A turn the user stopped on purpose needs no apology and no "ask
	// again" (#644, review d298 F6).
	if errors.Is(context.Cause(ctx), ErrStoppedByUser) {
		if partial {
			return "\n\n[Stopped.]"
		}
		return "[Stopped.]"
	}
	var why string
	switch cause := ctxerr.Classify(ctx, err); {
	case errors.Is(err, conversation.ErrTurnPanicked):
		why = "a fault in Vornik ended this chat turn; the log has the details"
	case errors.Is(err, conversation.ErrTurnDeadline):
		// The receiver's own turn bound, reported to a caller whose
		// context is still live (Slack's dispatch bound, #914).
		why = "this chat turn ran out its time limit"
	case cause == ctxerr.Timeout && ctx.Err() != nil:
		why = "this chat turn ran out its time limit"
	case cause == ctxerr.Cancelled:
		why = "the turn was cancelled"
	case cause == ctxerr.Timeout:
		why = "a model call timed out"
	default:
		why = "the model call failed"
	}
	if partial {
		return "\n\n[This reply was cut off: " + why + ". The text above is incomplete; ask again to get a full answer.]"
	}
	return "[Sorry, I could not answer: " + why + ". Please try again.]"
}

// postprocess applies the optional ResultPostprocessor to the
// final reply text. When unset, returns result.Text verbatim so
// channels with no transformation needs (GitHub today) keep the
// existing behaviour.
func (r *ChannelReceiver) postprocess(result Result) string {
	text := result.Text
	if r.ResultPostprocessor != nil {
		text = r.ResultPostprocessor(result)
	}
	// Art 50(1) footer for per-message channels, applied LAST so a
	// configured postprocessor cannot strip the legally required notice.
	return r.disclosureFooter(text)
}

// serveDisclosure delivers the Art 50(1) notice for per-session channels.
//
// The failure model here is deliberately asymmetric (design §4):
//
//   - Send fails      → FAIL CLOSED. Abort the turn. Silence beats an
//     undisclosed AI conversation, and if Send is broken
//     the reply would have failed anyway.
//   - store read fails → serve anyway. A duplicate notice is a UX blemish;
//     a skipped one is non-conformity.
//   - store write fails → continue. The human has been disclosed to, so the
//     obligation is met; only the evidence degraded.
func (r *ChannelReceiver) serveDisclosure(ctx context.Context, msg conversation.ChannelMessage) error {
	if r.Disclosure == nil {
		return nil
	}
	channel := r.Channel.Name()
	if aidisclosure.CadenceFor(channel) != aidisclosure.CadencePerSession {
		return nil // per-message channels carry it as a footer instead
	}

	// The identity the obligation is owed to is not always the session. A channel may
	// declare a coarser one — Slack's sessions are per-thread, but Art 50(1) is owed to
	// a PERSON at their first interaction, not to each thread they open. The notice is
	// still delivered to msg.SessionID below, because that is where they are reading.
	// The scope resolution and the Ensure/send/Record sequence are the shared
	// aidisclosure.Disclose primitive (design §11.4.2, GitHub #342), so a push
	// outside this receiver and a turn through it agree on who was told.
	sessionID := msg.SessionID
	_, err := r.Disclosure.Disclose(ctx, aidisclosure.Outbound{
		Channel: channel,
		Scope:   conversation.DisclosureScopeFor(r.Channel, msg),
		SendNotice: func(ctx context.Context, text string) error {
			// Not a reply: a turn that fails after it still tells the
			// user (#914).
			_, sendErr := r.Channel.Send(conversation.WithDisclosureSend(ctx), conversation.ChannelMessage{
				Source:    channel,
				SessionID: sessionID,
				Text:      text,
			})
			return sendErr
		},
		Served: func(c aidisclosure.Cadence) { r.observeDisclosureServed(channel, c.String()) },
		Failed: func(stage string) { r.observeDisclosureFailure(channel, stage) },
	})
	if err != nil {
		return fmt.Errorf(
			"dispatcher: AI Act Art 50 disclosure could not be delivered on %s/%s; "+
				"refusing to continue the turn undisclosed: %w",
			channel, sessionID, err)
	}
	return nil
}

// disclosureFooter appends the Art 50(1) notice to an outbound on
// per-message channels — email replies and GitHub comments are standalone
// artifacts that get forwarded, quoted, and read in isolation from the
// thread, so a once-per-session banner would not reach the reader.
//
// An empty reply stays empty: sendReply skips it, and a footer with no
// content behind it helps nobody.
func (r *ChannelReceiver) disclosureFooter(text string) string {
	if r.Disclosure == nil || text == "" {
		return text
	}
	channel := r.Channel.Name()
	if aidisclosure.CadenceFor(channel) != aidisclosure.CadencePerMessage {
		return text
	}
	r.observeDisclosureServed(channel, aidisclosure.CadencePerMessage.String())
	// The "---" rule keeps the notice "clear and distinguishable from
	// surrounding content" (Art 50(5)) as plain text, on every channel,
	// without relying on markup a reader's client may not render. Its one
	// spelling is aidisclosure.WithFooter (design §11.4.2).
	return aidisclosure.WithFooter(text, r.Disclosure.Notice())
}

func (r *ChannelReceiver) observeDisclosureServed(channel, cadence string) {
	if r.DisclosureMetrics != nil {
		r.DisclosureMetrics.DisclosureServed(channel, cadence)
	}
}

func (r *ChannelReceiver) observeDisclosureFailure(channel, stage string) {
	if r.DisclosureMetrics != nil {
		r.DisclosureMetrics.DisclosureFailed(channel, stage)
	}
}

// sendReply routes a final assistant text back through the
// Channel's Send. Empty replies are skipped — channels reject empty
// outbound messages and an empty Send is a noop the caller doesn't
// need to see in the audit log.
//
// Send errors are logged via the channel's name + the session ID
// so an operator can correlate "the bot replied in the chat but
// nothing landed in the inbox" with the underlying transport
// failure (e.g. SMTP 550 alias-not-permitted). Previously the
// error was discarded — symptom: the chat audit row recorded a
// reply, the recipient never got it, and journald had no signal.
func (r *ChannelReceiver) sendReply(ctx context.Context, sessionID, text string) {
	if text == "" {
		return
	}
	if _, err := r.Channel.Send(ctx, conversation.ChannelMessage{
		Source:    r.Channel.Name(),
		SessionID: sessionID,
		Text:      text,
	}); err != nil {
		r.logger().Warn().
			Err(err).
			Str("channel", r.Channel.Name()).
			Str("session_id", sessionID).
			Int("text_bytes", len(text)).
			Msg("dispatcher: outbound Send failed — reply never reached recipient")
	}
}

// logger returns the receiver's logger or a no-op fallback. The
// ChannelReceiver type was originally designed without a logger
// field; this helper hides that legacy so the sendReply error
// path can log without forcing every callsite to supply a logger.
// Wired to the Agent's logger when r.Agent is a *Agent (the
// production case); test stubs fall through to zerolog.Nop().
func (r *ChannelReceiver) logger() *zerolog.Logger {
	if a, ok := r.Agent.(*Agent); ok && a != nil {
		return &a.logger
	}
	nop := zerolog.Nop()
	return &nop
}

// SubjectOfTurn reads back the subject line enrichUserContent wrote into a
// stored user turn, "" when the turn has none.
func SubjectOfTurn(userMessage string) string {
	headers, _, _ := strings.Cut(userMessage, "\n\n")
	for _, line := range strings.Split(headers, "\n") {
		if subject, ok := strings.CutPrefix(line, "Subject: "); ok {
			return strings.TrimSpace(subject)
		}
	}
	return ""
}

// enrichUserContent folds the envelope context — the subject line and
// attachment metadata — into the user-visible message the dispatcher hands to
// the LLM. Without it the email channel (and any future channel that populates
// msg.Attachments) would persist attachment bytes as artifacts but the LLM
// would never learn the attachments existed, and a subject-borne instruction
// would be dropped entirely — `msg.Text` alone strips the envelope.
//
// Format kept terse so a chatty attachment list doesn't dominate
// the prompt:
//
//	Subject: add these books to rag
//
//	<msg.Text>
//
//	[Attached files]
//	- book.pdf (application/pdf, 2.3 MB) — artifact_id=art_abc123
//	- cover.jpg (image/jpeg, 188 KB) — artifact_id=art_def456
//
// When an attachment lacks an ArtifactID (no repo wired, or a
// channel that doesn't persist), the trailing "— artifact_id=..."
// segment is omitted so the LLM still sees the file's existence
// without a misleading "you can read it" hint.
//
// No subject and no attachments is unchanged: returns msg.Text verbatim so
// channels that carry neither (Telegram, GitHub, Slack today) keep their
// current single-line content shape. The subject comes from
// ChannelSpecific["subject"], which only the email channel populates today.
func enrichUserContent(msg conversation.ChannelMessage) string {
	subject := strings.TrimSpace(msg.ChannelSpecific[conversation.ChannelSpecificSubject])
	sender := strings.TrimSpace(msg.ChannelSpecific[conversation.ChannelSpecificSender])
	if len(msg.Attachments) == 0 && subject == "" && sender == "" {
		return msg.Text
	}
	var b strings.Builder
	// Envelope header block, then a blank line, then the body. Assembled as a
	// list so any combination of present/absent headers spaces correctly.
	//
	//   From:    who wrote this turn — keeps a multi-party thread attributable
	//            in history. SpeakerID feeds the operator-profile lookup but
	//            never reaches the prompt, so without this the lead saw a flat
	//            stream of user messages and could not tell correspondents
	//            apart.
	//   Subject: on email this routinely carries the whole instruction while
	//            the body is empty ("add these books to rag" + attachments).
	//            It used to be sanitised into ChannelSpecific and never read,
	//            leaving the LLM to guess (incident 2026-07-28).
	//
	// Channels supplying neither are byte-for-byte unchanged (fast path above).
	headers := make([]string, 0, 2)
	if sender != "" {
		headers = append(headers, "From: "+sender)
	}
	if subject != "" {
		headers = append(headers, "Subject: "+subject)
	}
	if len(headers) > 0 {
		b.WriteString(strings.Join(headers, "\n"))
		b.WriteString("\n\n")
	}
	b.WriteString(msg.Text)
	// A subject-only message (empty body, no files) needs no trailer — and
	// must not emit a dangling "[Attached files]" header with no entries.
	if len(msg.Attachments) == 0 {
		return strings.TrimRight(b.String(), "\n")
	}
	if msg.Text != "" && !strings.HasSuffix(msg.Text, "\n") {
		b.WriteString("\n")
	}
	b.WriteString("\n[Attached files]\n")
	for _, a := range msg.Attachments {
		b.WriteString("- ")
		if a.Name != "" {
			b.WriteString(a.Name)
		} else {
			b.WriteString("(unnamed)")
		}
		// Type + size — both optional; render only when present so
		// channels that don't advertise size up front don't emit
		// noisy "(0 bytes)" strings.
		segs := make([]string, 0, 2)
		if a.MimeType != "" {
			segs = append(segs, a.MimeType)
		}
		if a.SizeBytes > 0 {
			segs = append(segs, humanBytes(a.SizeBytes))
		}
		if len(segs) > 0 {
			b.WriteString(" (")
			b.WriteString(strings.Join(segs, ", "))
			b.WriteString(")")
		}
		if a.ArtifactID != "" {
			b.WriteString(" — artifact_id=")
			b.WriteString(a.ArtifactID)
		}
		b.WriteString("\n")
		if a.Extraction != nil {
			writeExtractionTrailer(&b, a)
		}
	}
	return b.String()
}

// writeExtractionTrailer renders an attachment's extraction summary, and
// states whether that extraction can stand in for the original.
//
// The distinction is load-bearing in both directions:
//
//   - DOCUMENTS keep the exact phrase "↳ ingested into project memory".
//     It is a protocol string, not prose: BuildLeadSystemPrompt's INBOUND
//     ATTACHMENTS branch (a) matches on it to tell the lead the work is
//     done, and agent.go and tools.go match on it too. Do not reword it.
//
//   - MEDIA must NOT say that. An image's extraction is OCR plus EXIF, so
//     branch (a) firing on a photo told the dispatcher to report the file
//     as ingested and schedule nothing — suppressing the vision handover
//     entirely (D4, live on the email channel before this change). The
//     media form surfaces the same extraction ids, so the lead can still
//     use the OCR text or transcript, but denies interpretation explicitly.
//
// The denial is phrased negatively ("has NOT been interpreted") on purpose.
// The failure mode is a model concluding it already has the answer, and an
// absent claim is a weaker guard than an explicit denial.
//
// see LLD § https://docs.vornik.io §4.5b
func writeExtractionTrailer(b *strings.Builder, a conversation.Attachment) {
	kind := mediakind.Classify(a.Name, a.MimeType)
	if mediakind.ExtractionSufficient(kind) {
		b.WriteString("    ↳ ingested into project memory (")
		if a.Extraction.Title != "" {
			b.WriteString(a.Extraction.Title)
			if a.Extraction.Author != "" {
				b.WriteString(" by ")
				b.WriteString(a.Extraction.Author)
			}
			b.WriteString("; ")
		}
		fmt.Fprintf(b, "%d sections, %d chunks; extracted_document_id=%s",
			a.Extraction.SectionCount,
			a.Extraction.ChunksIngested,
			a.Extraction.ExtractedDocumentID)
		b.WriteString(")\n")
		return
	}

	// Media: what the extraction actually contains, then what it is not.
	var what string
	switch kind {
	case mediakind.KindImage:
		what = "metadata + OCR text only — the image itself has NOT been interpreted"
	case mediakind.KindAudio:
		what = "transcript only — non-speech audio has NOT been interpreted"
	case mediakind.KindVideo:
		what = "transcript + sampled keyframes only — the video has NOT been interpreted as a whole"
	default:
		what = "partial extraction only — this file has NOT been interpreted"
	}
	fmt.Fprintf(b, "    ↳ %s (%d sections; extracted_document_id=%s)\n",
		what, a.Extraction.SectionCount, a.Extraction.ExtractedDocumentID)
}

// humanBytes renders a byte count as a short human-readable string.
// Kept inline so the receiver doesn't need a dependency on a units
// package. Three sig figs is plenty for an attachment-list prompt;
// the LLM doesn't act on the exact byte count.
func humanBytes(n int64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)
	switch {
	case n >= gib:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(gib))
	case n >= mib:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mib))
	case n >= kib:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kib))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// Compile-time guard: *ChannelReceiver satisfies the conversation
// Receiver contract.
var _ conversation.Receiver = (*ChannelReceiver)(nil)

// auditUser is the account behind a turn as the channel knows it, or "".
func (r *ChannelReceiver) auditUser(ctx context.Context, msg conversation.ChannelMessage) string {
	if r == nil || r.AuditUser == nil {
		return ""
	}
	return r.AuditUser(ctx, msg)
}

// taskPrincipal is the channel's attribution of a turn, or "".
func (r *ChannelReceiver) taskPrincipal(ctx context.Context, msg conversation.ChannelMessage) string {
	if r == nil || r.TaskPrincipal == nil {
		return ""
	}
	return r.TaskPrincipal(ctx, msg)
}

// noLaterDelivery reports whether ch cannot send a message after the current
// reply: it does not implement conversation.LaterDeliveryChannel, or says
// false. Closed by default (web-chat-design.md §4.2).
func noLaterDelivery(ch conversation.Channel) bool {
	l, ok := ch.(conversation.LaterDeliveryChannel)
	return !ok || !l.CanDeliverLater()
}
