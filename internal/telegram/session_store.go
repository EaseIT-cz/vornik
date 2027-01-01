package telegram

// SessionStore implements dispatcher.SessionStore for Telegram —
// slice 2 of the ConversationChannel rollout. Wraps an existing
// *Bot so the legacy in-memory conversations + activeProjects maps
// remain the authoritative state during the migration window;
// the store is a thin translation layer between the receiver's
// ChannelMessage shape and the Bot's per-chat getters.
//
// Two callers:
//   - dispatcher.ChannelReceiver consumes Load to build a
//     Request and Append to persist the post-turn state.
//   - Bot itself can keep reading b.conversations directly for
//     non-dispatcher flows (slash commands, forum routing) —
//     this store does not replace those.
//
// Speaker-rejection mirrors the GitHub adapter: when the Bot's
// allowlist denies the user, Load returns
// conversation.ErrSpeakerUnknown without touching the dispatcher,
// so unauthorised callers can't burn LLM budget.
//
// Whether the person may use the chat's active project is asked twice: by
// Bot.HandleMessage, which answers them (refuseActiveProject), and by Load,
// which gives a turn without access nothing (GitHub #1446).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/sessionstore"
)

const approximateCharsPerToken = 4

// artifactChatSender is the per-chat dispatcher.FileSender adapter. It binds a
// chat id to the Bot so the dispatcher's file tools (send_artifact,
// render_document) deliver without knowing Telegram's chat-id model — the
// channel-agnostic seam that lets non-Telegram channels (email) implement file
// delivery too. Delegates to the Bot's streaming upload.
type artifactChatSender struct {
	bot    *Bot
	chatID int64
}

func (a artifactChatSender) SendArtifactFile(ctx context.Context, fileName string, content io.Reader, caption string) error {
	return a.bot.SendDocumentReader(ctx, a.chatID, content, fileName, caption)
}

// SessionStore is the dispatcher-facing session adapter for
// Telegram. Holds a reference to the Bot whose state it wraps and
// the registry needed to resolve lead-system prompts.
type SessionStore struct {
	bot      *Bot
	registry *registry.Registry
}

// NewSessionStore builds a Telegram SessionStore over the given
// Bot. Registry is optional — when nil (or when no project is
// pinned), LeadSystemPrompt stays empty and the dispatcher renders
// its default system prompt.
func NewSessionStore(bot *Bot, reg *registry.Registry) *SessionStore {
	return &SessionStore{bot: bot, registry: reg}
}

// Load implements dispatcher.SessionStore. Resolves the chat_id +
// user_id from the inbound message, checks the speaker against the
// Bot's allowlist, and assembles the per-chat Session snapshot the
// receiver hands the dispatcher.
func (s *SessionStore) Load(ctx context.Context, msg conversation.ChannelMessage) (dispatcher.Session, error) {
	chatID, err := strconv.ParseInt(msg.SessionID, 10, 64)
	if err != nil {
		return dispatcher.Session{}, fmt.Errorf("telegram: SessionID %q is not a chat_id: %w", msg.SessionID, err)
	}

	// The fence (§15.18): a moved session drops every lane of the chat first,
	// so the rehydrate below reads the row.
	s.bot.fenceChat(ctx, chatID)

	// Restart / replica-failover rehydrate, also done before the bot's own
	// check. Errors are logged inside the persister and ignored here (a
	// transient DB blip just degrades to a fresh session).
	s.bot.restoreChat(ctx, chatID)
	// A task-completion followup pins this turn to the completed task's project
	// (ChannelSpecific["project_override"]); otherwise use the chat's active
	// project. This is what makes T-3641's followup run under ITS project's
	// lead + lane, not whatever the operator switched to afterward.
	began := s.bot.projectChoice(chatID)
	project := msg.ChannelSpecific["project_override"]
	if project == "" {
		project = began.Project
	}
	// SpeakerID is optional on synthetic / system inbounds. Only
	// parse + check when it's present so server-internal callers
	// (autonomy notifications, retro replays) don't trip the
	// allowlist gate.
	var userID int64
	if msg.SpeakerID != "" {
		userID, err = strconv.ParseInt(msg.SpeakerID, 10, 64)
		if err != nil {
			return dispatcher.Session{}, fmt.Errorf("telegram: SpeakerID %q is not a user_id: %w", msg.SpeakerID, err)
		}
		if !s.bot.IsAllowed(userID) {
			return dispatcher.Session{}, conversation.ErrSpeakerUnknown
		}
	}
	// The project of the turn can come from the stored row, which is older than
	// the person's present access: without it neither project nor history is
	// given (GitHub #1446).
	if allowed := s.bot.projectsForTurn(chatID, userID, project); project != "" && !authz.ScopeAllows(allowed, project) {
		return dispatcher.Session{}, conversation.ErrSpeakerUnknown
	}

	conv := s.bot.getConversation(chatID, project)
	// MessagesForLLM applies read-path compaction when a compactor is wired
	// (overflow turns become a topic gist); without one it returns the same
	// payload GetMessages() would. Persistence (Append) still stores raw
	// history — compaction is a send-time view only.
	history := conv.MessagesForLLM()
	// In a group the others' messages are not this person's words (GitHub
	// #1751). A turn that the bot starts has the access of the group's project
	// only, and goes on with what was asked.
	var stored map[string]string
	if chatID < 0 && userID != 0 {
		history, stored = markOthers(history, userID)
	}
	// The dispatcher runs under THIS turn's project (followup override or the
	// chat's active pin), which drives the lead persona below.
	activeProject := project
	estimatedTokens := conv.EstimateTokens() + len(msg.Text)/approximateCharsPerToken

	sess := dispatcher.Session{
		History:            history,
		StoredText:         stored,
		ActiveProject:      activeProject,
		ProjectChoice:      began.Choice,
		ChatID:             chatID,
		FileSender:         artifactChatSender{bot: s.bot, chatID: chatID},
		AllowedProjects:    s.bot.projectsForTurn(chatID, userID, project),
		ContextTier:        chat.TierFromUsage(estimatedTokens, s.bot.config.MaxHistoryTokens),
		ContextHeadroomPct: chat.HeadroomPct(estimatedTokens, s.bot.config.MaxHistoryTokens),
	}

	// Lead-system-prompt resolution mirrors GitHub: only when both
	// a registry and an active project are wired AND the project
	// has a lead role configured. Absent any piece, the dispatcher
	// falls back to its default prompt (still functional, just
	// without the project's persona).
	if s.registry != nil && activeProject != "" {
		project := s.registry.GetProject(activeProject)
		if project != nil {
			sess.AvailableProjects = s.bot.projectsIn(sess.AllowedProjects)
			if leadPrompt, _ := dispatcher.ResolveLeadPrompt(s.registry, activeProject); leadPrompt != "" {
				swarm := s.registry.GetSwarm(project.SwarmID)
				sess.LeadSystemPrompt = dispatcher.BuildLeadSystemPrompt(project, swarm, leadPrompt, sess.AvailableProjects)
			}
		}
	}

	return sess, nil
}

// restoreChat loads the stored conversation of a chat that this process does
// not hold, with its active project (a restart, or another node before). The
// caller then asks whether the person may use that project.
func (b *Bot) restoreChat(ctx context.Context, chatID int64) {
	persister := b.sessionPersisterRef()
	if persister == nil || b.hasAnyInMemorySession(chatID) {
		return
	}
	if history, project, found, err := persister.Load(ctx, strconv.FormatInt(chatID, 10)); err == nil && found {
		kept := dispatcher.WithoutOldSwitch(history, project)
		if cut := len(history) - len(kept); cut > 0 {
			b.logger.Warn().Int64("chat_id", chatID).Str("project_id", project).Int("messages", cut).
				Msg("telegram: cut the part of a stored conversation that may come from another project (GitHub #1473)")
		}
		b.setActiveProject(chatID, project)
		b.hydrateSession(chatID, project, chat.WithoutGroupResults(chatID, kept))
	}
}

// Append implements dispatcher.SessionStore. The dispatcher's full post-turn
// message slice replaces the conversation in which the turn began
// (result.Began), also when the turn switched the project: another project's
// conversation gets nothing of it (GitHub #1473).
func (s *SessionStore) Append(ctx context.Context, msg conversation.ChannelMessage, result dispatcher.Result) error {
	if len(result.Messages) == 0 {
		// Defensive: empty post-turn Messages would wipe history.
		// Skip rather than discard state on a dispatcher error path
		// (mirrors githubSessionStore.Append).
		return nil
	}
	chatID, err := strconv.ParseInt(msg.SessionID, 10, 64)
	if err != nil {
		return fmt.Errorf("telegram: Append SessionID %q is not a chat_id: %w", msg.SessionID, err)
	}

	messages := chat.WithoutGroupResults(chatID, result.Messages)
	lane := result.Began.Project
	s.bot.resetInMemoryConversation(chatID, lane)
	conv := s.bot.getConversation(chatID, lane)
	for _, m := range messages {
		conv.AddMessage(m)
	}

	// Only a person's turn can switch the chat. A follow-up that the bot starts
	// after a task has no speaker, and nobody asked it to move them.
	speaker, err := strconv.ParseInt(msg.SpeakerID, 10, 64)
	asked := err == nil && result.NewProject != ""
	switched := asked && s.bot.switchAfterTurn(chatID, result.Began, result.NewProject)

	// One row per chat: the active project with its own conversation, so a
	// restart neither undoes a switch nor a /project sent during the turn. A
	// conversation that is not active stays in memory only.
	active := s.bot.getActiveProject(chatID)
	history := messages
	if active != lane {
		history = s.bot.getConversation(chatID, active).GetMessages()
	}
	s.saveActive(ctx, chatID, active, history)
	if asked {
		s.tellSwitch(ctx, chatID, speaker, active, switched, result)
	}
	return nil
}

// tellSwitch says where the chat's next message goes, after a turn that asked
// for another project. It says nothing when the chat was there already.
func (s *SessionStore) tellSwitch(ctx context.Context, chatID, speaker int64, active string, switched bool, result dispatcher.Result) {
	s.bot.logger.Info().Int64("chat_id", chatID).Str("from", result.Began.Project).Str("to", result.NewProject).
		Str("active", active).Bool("switched", switched).Msg("telegram: a turn asked for another project")
	var text string
	switch {
	case switched:
		text = fmt.Sprintf("Switched to project '%s'. The next message continues the conversation of that project.", active)
	case active != result.NewProject:
		text = fmt.Sprintf("This chat stays in project '%s', chosen meanwhile.", active)
	default:
		return
	}
	if err := s.bot.sendMessage(ctx, chatID, text); err != nil {
		s.bot.logger.Warn().Err(err).Int64("chat_id", chatID).Msg("telegram: the chat was not told which project is active")
	}
	if switched {
		s.bot.offerMission(ctx, chatID, speaker, active)
	}
}

// saveActive writes the chat's one stored row.
func (s *SessionStore) saveActive(ctx context.Context, chatID int64, project string, history []chat.Message) {
	persister := s.bot.sessionPersisterRef()
	if persister == nil {
		return
	}
	if err := persister.Save(ctx, strconv.FormatInt(chatID, 10), project, history); errors.Is(err, sessionstore.ErrSessionMoved) {
		// Erased or moved while this turn ran: keep no lane of it.
		s.bot.dropChatLanes(chatID)
	}
}

// Compile-time guard: *SessionStore satisfies the dispatcher
// contract.
var _ dispatcher.SessionStore = (*SessionStore)(nil)
