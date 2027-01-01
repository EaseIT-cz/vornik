package telegram

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"vornik.io/vornik/internal/conversation"
)

// Channel adapts an existing *Bot to the conversation.Channel and
// conversation.StreamingChannel interfaces (slice 2 of the
// ConversationChannel rollout; see
// https://docs.vornik.io).
//
// Post-migration shape: the Channel is purely an OUTBOUND delegate.
// Bot drives inbound dispatch directly via SetReceiver +
// handleReceiverTurn — the receiver is set on the Bot itself, not
// through the Channel. Send / StreamingSend / ListSessions /
// ResolveSpeaker route through the wrapped *Bot.
type Channel struct {
	bot *Bot
}

// NewChannel wraps an existing *Bot. The returned Channel is an
// outbound-only delegate — see the type doc comment. Inbound
// dispatch is wired separately via Bot.SetReceiver.
func NewChannel(b *Bot) *Channel {
	return &Channel{bot: b}
}

// Name implements conversation.Channel.
func (c *Channel) Name() string { return "telegram" }

// CanDeliverLater reports true: a finished task reaches this channel through its own follow-up map and auto-resume
// (web-chat-design.md §4.2; the service's parity test checks the pairing).
func (c *Channel) CanDeliverLater() bool { return true }

// MayStillRead reports whether the person of a private chat may read a
// project's results now; without a project, whether they may use the bot
// (conversation.MayStillRead, GitHub #1417). A private chat's id is its
// person's, whoever the caller names. A group has no one person to ask about.
func (c *Channel) MayStillRead(sessionID, _, projectID string) bool {
	chatID, err := parseTelegramSessionID(sessionID)
	switch {
	case err != nil:
		return false
	case chatID <= 0:
		return true
	case projectID == "":
		return c.bot.authorize(chatID).Allowed
	}
	return c.bot.UserCanAccessProject(chatID, projectID)
}

// Start satisfies the conversation.Channel interface. The receiver
// argument is unused — Bot drives dispatch via SetReceiver, not the
// Channel. Delegates to Bot.Start so daemons that lifecycle the bot
// through the Channel object still see the poll loop come up.
func (c *Channel) Start(ctx context.Context, _ conversation.Receiver) error {
	return c.bot.Start(ctx)
}

// Stop satisfies conversation.Channel by delegating to Bot.Stop.
func (c *Channel) Stop() error {
	return c.bot.Stop()
}

// Send delivers a one-shot outbound message. The SessionID is
// interpreted as a Telegram chat_id (decimal string). Returns the
// Telegram message_id as a decimal string so the dispatcher can
// correlate replies via InReplyTo on future inbound turns.
//
// Voice MVP slice 3: when the chat's most recent inbound was a voice
// message AND a TTS provider is wired, Send synthesises the text and
// posts via Telegram's sendVoice instead of sendMessage. On TTS
// failure (oversize text, missing model, etc.) the path falls back
// to a text-only sendMessage with the original body. The
// voice/text decision is owned by the channel adapter per the
// design doc; the dispatcher never knows.
func (c *Channel) Send(ctx context.Context, msg conversation.ChannelMessage) (string, error) {
	chatID, err := parseTelegramSessionID(msg.SessionID)
	if err != nil {
		return "", err
	}
	// A message carrying interactive buttons (a steering/approval prompt)
	// renders as an inline keyboard, never as voice — the operator taps a
	// choice.
	if len(msg.Buttons) > 0 {
		markup := inlineMarkupFromButtons(msg.Buttons)
		id, err := c.bot.sendPromptGetID(ctx, chatID, msg.Text, &markup, nil)
		if err != nil {
			return "", err
		}
		c.bot.taskNotices.Sent(ctx, "telegram", msg, strconv.FormatInt(id, 10))
		return strconv.FormatInt(id, 10), nil
	}
	// A value to copy is no use when it is read aloud, so it goes as text.
	voiceMode := c.bot.shouldReplyAsVoice(chatID) && !credentialPlaceRE.MatchString(msg.Text)
	c.bot.logger.Info().
		Int64("chat_id", chatID).
		Int("text_len", len(msg.Text)).
		Bool("voice_mode", voiceMode).
		Bool("tts_wired", c.bot.voice.TTS != nil).
		Bool("tracker_says_voice", c.bot.voiceTracker != nil && c.bot.voiceTracker.IsVoice(chatID)).
		Msg("telegram channel.Send: deciding reply mode")
	if voiceMode {
		sentID, ok, sendErr := c.bot.sendVoiceReply(ctx, chatID, msg.Text)
		if ok {
			c.bot.logger.Info().
				Int64("chat_id", chatID).
				Str("message_id", sentID).
				Msg("telegram channel.Send: voice reply delivered")
			c.bot.taskNotices.Sent(ctx, "telegram", msg, sentID)
			return sentID, nil
		}
		if sendErr != nil {
			c.bot.logger.Warn().Err(sendErr).Int64("chat_id", chatID).
				Msg("voice: TTS reply failed; falling back to text")
		} else {
			c.bot.logger.Info().Int64("chat_id", chatID).
				Msg("voice: TTS reply not produced (e.g. length-cap, empty text); falling back to text")
		}
		// Fall through to text send.
	}
	id, err := c.bot.sendMessageGetID(ctx, chatID, c.bot.fillCredentials(ctx, chatID, msg.Text))
	if err != nil {
		return "", err
	}
	c.bot.logger.Info().
		Int64("chat_id", chatID).
		Int64("message_id", id).
		Msg("telegram channel.Send: text reply delivered")
	c.bot.taskNotices.Sent(ctx, "telegram", msg, strconv.FormatInt(id, 10))
	return strconv.FormatInt(id, 10), nil
}

// ListSessions returns a snapshot of chats the bot has seen at least
// one authorised message from. Reads the in-memory chatUsers map
// populated by HandleMessage's recordChatUser call; survives until a
// persistence-backed session listing replaces it.
func (c *Channel) ListSessions(_ context.Context) ([]conversation.Session, error) {
	c.bot.followupMu.Lock()
	ids := make([]int64, 0, len(c.bot.chatUsers))
	for chatID := range c.bot.chatUsers {
		ids = append(ids, chatID)
	}
	c.bot.followupMu.Unlock()

	out := make([]conversation.Session, 0, len(ids))
	for _, chatID := range ids {
		out = append(out, conversation.Session{
			ID:               strconv.FormatInt(chatID, 10),
			ParticipantCount: 1,
		})
	}
	return out, nil
}

// ResolveSpeaker maps a Telegram user_id (decimal string) to a
// Speaker. Returns ErrSpeakerUnknown when the bot is configured with
// an allowlist and the user is not on it. Dev-mode (empty allowlist)
// passes through unconditionally to match Bot.IsAllowed semantics.
func (c *Channel) ResolveSpeaker(_ context.Context, channelSpeakerID string) (conversation.Speaker, error) {
	userID, err := strconv.ParseInt(channelSpeakerID, 10, 64)
	if err != nil {
		return conversation.Speaker{}, conversation.ErrSpeakerUnknown
	}
	if !c.bot.IsAllowed(userID) {
		return conversation.Speaker{}, conversation.ErrSpeakerUnknown
	}
	return conversation.Speaker{
		ID:          "telegram:" + channelSpeakerID,
		DisplayName: "Telegram user " + channelSpeakerID,
	}, nil
}

// defaultTelegramEditInterval is the floor between successive
// editMessageText calls in a single Stream. Telegram's documented
// "edits per second" secondary limit kicks in around 1/s per chat;
// 750ms keeps us safely below.
const defaultTelegramEditInterval = 750 * time.Millisecond

// StreamingSend implements conversation.StreamingChannel. The
// returned Stream sends a single-character placeholder, then
// coalesces Append calls into editMessageText edits respecting
// defaultTelegramEditInterval. On error the dispatcher falls back
// to Channel.Send per the ConversationChannel design.
//
// Voice short-circuit: when the chat is in voice-reply mode (last
// inbound was a voice message and TTS is wired), we refuse to
// stream and return ErrVoiceModeNoStream. Telegram has no way to
// progressively update an audio bubble — TTS needs the complete
// text to synthesise a single OGG/Opus file. The dispatcher's
// existing fallback ("on StreamingSend error, route through
// Channel.Send") then takes the one-shot path, where the voice
// branch lives. Without this guard, streaming bypasses the voice
// path entirely and voice replies silently degrade to text edits.
func (c *Channel) StreamingSend(ctx context.Context, sessionID string) (conversation.Stream, error) {
	chatID, err := parseTelegramSessionID(sessionID)
	if err != nil {
		return nil, err
	}
	if c.bot.shouldReplyAsVoice(chatID) {
		c.bot.logger.Info().
			Int64("chat_id", chatID).
			Msg("telegram: refusing streaming for voice-mode chat — dispatcher will fall back to Channel.Send")
		return nil, ErrVoiceModeNoStream
	}
	msgID, err := c.bot.sendMessageGetID(ctx, chatID, telegramStreamPlaceholder)
	if err != nil {
		return nil, err
	}
	stream := &telegramStream{
		bot:          c.bot,
		ctx:          ctx,
		chatID:       chatID,
		messageID:    msgID,
		minEditEvery: defaultTelegramEditInterval,
	}
	c.bot.openStreams.put(chatID, stream)
	return stream, nil
}

// ErrVoiceModeNoStream is the sentinel StreamingSend returns when
// the chat's most-recent inbound was a voice message and the bot
// has TTS wired. The dispatcher reacts to any StreamingSend error
// by falling back to a one-shot Channel.Send, which is where the
// voice-reply path lives.
var ErrVoiceModeNoStream = streamConstError("telegram: voice mode active; use Channel.Send for one-shot voice reply")

// telegramStreamPlaceholder is the initial body of a streaming
// outbound. Telegram rejects sending an empty-string message, so we
// post a single bullet that the first Append edit replaces.
const telegramStreamPlaceholder = "…"

// telegramStream implements conversation.Stream over
// Bot.editMessageText. Internally rate-limited so callers don't
// throttle.
type telegramStream struct {
	bot          *Bot
	ctx          context.Context
	chatID       int64
	messageID    int64
	minEditEvery time.Duration

	mu         sync.Mutex
	buf        string
	lastEdit   time.Time
	terminated error
	// growthOver: an edit in mid-answer failed, so only Close edits again (#1394).
	growthOver bool
	// status is the turn's progress line, shown above buf while the turn
	// runs and removed by Close (#642). statusShown records that an edit
	// carried one, so Close clears it even with no text.
	status      string
	statusShown bool
}

// Append appends text to the accumulated stream body. Edits the
// upstream message at most once per minEditEvery; intermediate
// appends are buffered and flushed on the next edit or on Close.
// Returns an error only once the stream was closed: a failed edit
// leaves the text to Close (#1394).
func (s *telegramStream) Append(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.terminated != nil {
		return s.terminated
	}
	s.buf += text
	s.flushLocked()
	return nil
}

// setStatus shows the turn's progress line above the text, under the same
// edit floor as Append. Caller does not hold s.mu.
func (s *telegramStream) setStatus(status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.terminated != nil {
		return
	}
	s.status = status
	s.flushLocked()
}

// flushLocked edits the message if the edit floor allows. Caller holds s.mu.
//
// Telegram may have applied an edit whose reply was lost. Reported as an error,
// it made the receiver send the whole answer beside the edited one, so Close's
// repeated edit decides instead (#1394).
func (s *telegramStream) flushLocked() {
	if s.growthOver || time.Since(s.lastEdit) < s.minEditEvery {
		return
	}
	// One that Telegram refuses is not made again: the next carries its text.
	if err := s.edit(s.bot.editMessageText, streamEditTimeout); err != nil {
		s.growthOver = true
		s.bot.logger.Warn().Err(err).Int64("chat_id", s.chatID).
			Msg("telegram: an edit in mid-answer failed; the final edit will show the whole answer")
	}
	s.lastEdit = time.Now()
}

// rendered is what an edit shows: the status above the text while the turn
// runs. Caller holds s.mu.
func (s *telegramStream) rendered() string {
	switch {
	case s.status == "":
		return s.buf
	case s.buf == "":
		return s.status
	default:
		return s.status + "\n\n" + s.buf
	}
}

// Close flushes any buffered Append delta as a final edit and marks
// the stream terminated. Its error means that the answer may not have
// arrived, and the receiver sends it whole. Returns the Telegram message_id of the
// edited message as a decimal string, matching Channel.Send.
// Idempotent: a second Close returns ErrStreamClosed.
func (s *telegramStream) Close() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.terminated != nil {
		return "", s.terminated
	}
	s.bot.openStreams.remove(s.chatID, s)
	// The final edit carries the text alone: the status goes with the turn
	// (#642). With no text, a shown status is replaced by the placeholder.
	s.status = ""
	if s.buf != "" || s.statusShown {
		if err := s.edit(s.bot.editFinalText, streamEditTimeout+telegramRetryAfterCap); err != nil {
			s.terminated = err
			return "", err
		}
	}
	// Art 50(2): the complete streamed reply, as the last edit sent it.
	ctx := context.WithoutCancel(s.ctx)
	sent, _ := editText(s.bot.fillCredentials(ctx, s.chatID, s.buf))
	s.bot.recordAIText(ctx, sent)
	s.terminated = ErrStreamClosed
	return strconv.FormatInt(s.messageID, 10), nil
}

// streamEditTimeout bounds one editMessageText call of a stream.
const streamEditTimeout = 15 * time.Second

// edit pushes the buffer to Telegram. Caller holds s.mu.
//
// The edit runs on the stream's context with its cancellation stripped and
// its own bound (GitHub #142 #20, outcome-quality LLD §S6). It used to ride
// the turn's context, so when the turn ran out its time limit the final
// flush, and the notice that says the reply was cut off, were refused on the
// expired context and the chat kept a partial preview that read like a
// finished answer.
func (s *telegramStream) edit(send func(ctx context.Context, chatID, messageID int64, text string) error, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), limit)
	defer cancel()
	body := s.bot.fillCredentials(ctx, s.chatID, s.rendered())
	if body == "" {
		body = telegramStreamPlaceholder
	}
	// Set before the call on purpose: if this edit fails after an earlier
	// one showed a status, Close must still try to clear it (review eb73 F2).
	if s.status != "" {
		s.statusShown = true
	}
	return send(ctx, s.chatID, s.messageID, body)
}

// ErrStreamClosed is the terminal sentinel returned by Append and
// Close once a stream has finalised. Exported so callers / tests
// can branch on it via errors.Is.
var ErrStreamClosed = streamConstError("telegram: stream closed")

type streamConstError string

func (e streamConstError) Error() string { return string(e) }

// parseTelegramSessionID parses a SessionID string into a Telegram
// chat_id. Returns a descriptive error rather than silently coercing
// so dispatcher bugs surface as routing errors not silent drops.
func parseTelegramSessionID(sessionID string) (int64, error) {
	if sessionID == "" {
		return 0, fmt.Errorf("telegram: empty SessionID")
	}
	id, err := strconv.ParseInt(sessionID, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("telegram: SessionID %q is not a chat_id: %w", sessionID, err)
	}
	return id, nil
}

// MessageToChannelMessage translates a *Message into the generic
// ChannelMessage envelope. Forum thread IDs and reply-to-message IDs
// move into ChannelSpecific / InReplyTo so the dispatcher can reason
// about them without importing this package.
//
// UserID == 0 is treated as a synthetic / server-internal turn
// (auto-resume after a watched task completes). SpeakerID is left
// empty in that case so the SessionStore's allowlist check skips —
// auto-resume is not user-authenticated, it's server-driven.
func MessageToChannelMessage(msg *Message) conversation.ChannelMessage {
	cs := map[string]string{}
	if msg.MessageThreadID != 0 {
		cs["telegram_thread_id"] = strconv.FormatInt(msg.MessageThreadID, 10)
	}
	if msg.Username != "" {
		cs["telegram_username"] = msg.Username
	}
	// Each member's words carry their name (GitHub #1751).
	if who := groupSender(msg); who != "" {
		cs[conversation.ChannelSpecificSender] = who
	}
	if msg.FileID != "" {
		cs["telegram_file_id"] = msg.FileID
	}
	if msg.FileName != "" {
		cs["telegram_file_name"] = msg.FileName
	}
	// Voice MVP slice 3: surface the inbound voice metadata onto
	// ChannelSpecific so downstream consumers can branch without
	// having to peek inside the telegram package. The dispatcher
	// ignores these keys; future audit / session-store integrations
	// (slice 6) read them for spend attribution and replay.
	if msg.IsVoice {
		cs["voice.inbound"] = "true"
		if msg.VoiceTranscript.DurationMs > 0 {
			cs["voice.duration_ms"] = strconv.FormatInt(msg.VoiceTranscript.DurationMs, 10)
		}
		if msg.VoiceTranscript.Confidence > 0 {
			cs["voice.transcript_confidence"] = strconv.FormatFloat(msg.VoiceTranscript.Confidence, 'f', 4, 64)
		}
		if msg.VoiceTranscript.Language != "" {
			cs["voice.language"] = msg.VoiceTranscript.Language
		}
	}
	// Pin a followup turn to the completed task's project (2026-07-08). The
	// SessionStore reads this to select the (chat, project) lane + lead persona
	// instead of the chat's current /project pin.
	if msg.ProjectOverride != "" {
		cs["project_override"] = msg.ProjectOverride
	}
	var inReplyTo string
	if msg.ReplyToMessageID != 0 {
		inReplyTo = strconv.FormatInt(msg.ReplyToMessageID, 10)
	}
	var threadID string
	if msg.MessageThreadID != 0 {
		threadID = strconv.FormatInt(msg.MessageThreadID, 10)
	}
	var speakerID string
	if msg.UserID != 0 {
		speakerID = strconv.FormatInt(msg.UserID, 10)
	}
	// Attachments: Telegram used to populate NONE, which meant the generic
	// media path (classification, capability gate, inline pixels) saw an
	// empty list on the very channel most attachments arrive through —
	// the file was mentioned only as prose inside msg.Text. Surfacing it
	// here is additive: the SYSTEM trailer in msg.Text and the
	// create_task input_files contract are unchanged, so the lead's
	// host-path handling keeps working exactly as before.
	//
	// ChannelRef carries the downloaded host path; the dispatcher's fetch
	// seam reads bytes from it under an allowlisted-root check. Voice is
	// deliberately excluded — it is already transcribed into Text by the
	// STT path before this runs, so re-surfacing it as an attachment
	// would double-report one utterance.
	//
	// see LLD § https://docs.vornik.io §4.3.0
	var attachments []conversation.Attachment
	if msg.DownloadedPath != "" && !msg.IsVoice {
		name := msg.FileName
		if name == "" {
			name = filepath.Base(msg.DownloadedPath)
		}
		attachments = append(attachments, conversation.Attachment{
			Name:       name,
			MimeType:   msg.MimeTypeHint,
			ChannelRef: msg.DownloadedPath,
		})
	}
	return conversation.ChannelMessage{
		Source:          "telegram",
		ID:              strconv.FormatInt(msg.ID, 10),
		SessionID:       strconv.FormatInt(msg.ChatID, 10),
		SpeakerID:       speakerID,
		Text:            msg.Text,
		Typed:           !msg.NotOwnWords && !msg.IsVoice && msg.FileID == "" && msg.FileName == "" && msg.UserID != 0,
		Attachments:     attachments,
		InReplyTo:       inReplyTo,
		ThreadID:        threadID,
		Timestamp:       time.Now(),
		ChannelSpecific: cs,
	}
}

// Compile-time guarantees: *Channel satisfies the conversation
// contract. Breaks the build first if the interface drifts.
var (
	_ conversation.Channel          = (*Channel)(nil)
	_ conversation.StreamingChannel = (*Channel)(nil)
	_ conversation.Stream           = (*telegramStream)(nil)
)
