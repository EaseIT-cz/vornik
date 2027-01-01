package ui

// Per-project web chat surface. GET /ui/projects/<id>/chat
// renders the page; POST /ui/projects/<id>/chat/messages
// dispatches one turn synchronously and re-renders with the
// reply appended.
//
// Session strategy: a UUID cookie ("vornik_chat_session") names
// the browser session; the in-memory webchat.SessionStore keeps
// per-cookie history for the daemon's lifetime. Daemon restart
// clears history — operators re-prompt, matching the GitHub App
// channel's contract.
//
// Streaming: out of scope for this slice. Each POST blocks the
// HTTP response until the dispatcher returns the final reply.
// Adding SSE later is additive — implement
// conversation.StreamingChannel on *webchat.Channel and the
// existing dispatcher.ChannelReceiver picks it up.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/httpx/realip"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/retention"
	"vornik.io/vornik/internal/sessionstore"
	"vornik.io/vornik/internal/webchat"
)

// chatSessionCookie names the cookie that ties a browser to its
// per-project chat history. The value is a random hex string. The history
// belongs to the signed-in person as well (chatKey), and a logout clears the
// cookie; two browsers sharing an API key get independent chats.
const chatSessionCookie = authsession.ChatCookieName

var chatRandRead = rand.Read

// ChatDispatcher is the narrow dispatcher contract the chat UI
// handler depends on. *dispatcher.Agent implements Process /
// ProcessStreaming and therefore satisfies dispatcher.Doer;
// re-exporting that interface here lets the UI wire to it without
// importing dispatcher transitively in every test build.
type ChatDispatcher = dispatcher.Doer

// chatDispatchTimeout caps how long the UI waits for one chat
// turn to land. Mirrors the Telegram bot's default DispatchTimeout
// (5 minutes) — short enough that a stalled model fails visibly,
// long enough for the curated lead-model defaults.
const chatDispatchTimeout = 5 * time.Minute

// WithChatDispatcher wires the dispatcher backing the per-project
// chat surface. nil is allowed — the chat page then renders a
// "chat not configured" banner instead of returning 500.
func WithChatDispatcher(d ChatDispatcher) ServerOption {
	return func(s *Server) { s.chatDispatcher = d }
}

// WithAIDisclosure wires the EU AI Act Art 50(1) disclosure service into
// the web-chat surface. Nil is tolerated so tests and minimal builds keep
// working, but a production wiring that leaves it nil is non-conforming:
// web chat is a system intended to interact directly with natural persons.
func WithAIDisclosure(d *aidisclosure.Service) ServerOption {
	return func(s *Server) { s.aiDisclosure = d }
}

// WithDisclosureMetrics wires the Art 50 serve/failure observer into the
// web-chat receiver.
//
// Web chat is the fifth ChannelReceiver construction site and the easiest to
// forget — it lives in the ui package rather than beside the other four in
// internal/service, which is exactly how it was missed until the source-level
// guard in TestEveryChannelReceiverWiresTheDisclosureMetrics named it.
func WithDisclosureMetrics(o dispatcher.DisclosureObserver) ServerOption {
	return func(s *Server) { s.disclosureMetrics = o }
}

// WithChatMemoryConfirmations wires the shared-scope memory-write
// acknowledgement store into the web-chat receiver (chat memory-write design
// §5.3.2 step 2), so a human's acknowledgement typed in web chat can discharge
// a pending shared write. Nil leaves the hook dormant. Web chat is the fifth
// ChannelReceiver construction site — the source-level guard
// TestEveryChannelReceiverWiresMemoryWriteConfirmations names it if this is
// forgotten.
func WithChatMemoryConfirmations(r persistence.ChatMemoryWriteConfirmationRepository) ServerOption {
	return func(s *Server) { s.chatMemoryConfirmations = r }
}

// WithMediaSight wires inline media perception into the web-chat receiver.
// Nil (the default) means every media attachment hands over to the vision
// role, which is the safe behaviour rather than a degraded one.
func WithMediaSight(m *dispatcher.MediaSight) ServerOption {
	return func(s *Server) { s.mediaSight = m }
}

// WithChatSessionPersister wires the DB-backed persistence layer
// for every webchat SessionStore the UI lazily constructs. Nil
// keeps the pre-feature in-memory-only behaviour — a rolling
// restart drops the in-flight chat history, replicas can't pick
// each other's conversations up. Production wires this off
// c.repos.ChannelSessions.
func WithChatSessionPersister(p *sessionstore.Persister) ServerOption {
	return func(s *Server) { s.chatSessionPersister = p }
}

// WithChatContextBudget sets the token-window budget the webchat
// SessionStore uses to compute the per-turn context-budget tier.
// Zero (the default) leaves the tier surface disabled — no badge in
// the chat panel, no behavioural change to the dispatcher (deferred
// tool loading still kicks in once the catalog grows past its own
// threshold). Operators with a configured model context size pin
// this to that size so the four-tier signal is meaningful.
func WithChatContextBudget(tokens int) ServerOption {
	return func(s *Server) {
		if tokens > 0 {
			s.chatContextBudget = tokens
		}
	}
}

// WithWebUIBaseURL stamps the daemon's externally-reachable base
// URL on the UI server. Used by the chat surface to render
// deliverable links in assistant replies. Empty falls back to a
// relative-path rendering — clickable for browser users in the
// same origin; not portable outside.
func WithWebUIBaseURL(url string) ServerOption {
	return func(s *Server) { s.webUIBaseURL = strings.TrimRight(url, "/") }
}

// ChatPageData backs the chat template render. Title + CurrentPage
// mirror every other UI page so the shared nav template renders
// the right active link.
type ChatPageData struct {
	Title       string
	CurrentPage string

	ProjectID   string
	ProjectName string

	// ConnectProvider links the model-provider page beside the error: a
	// managed instance with no chat dispatcher (GitHub #807).
	ConnectProvider bool

	// Prefill is the question carried from the home page's Ask box (#756,
	// design §14.2): it fills the composer, escaped by html/template, and
	// is never sent until the person presses Send.
	Prefill string

	// History is the conversation so far, oldest-first. Each entry
	// has a Role ("user" / "assistant") and a Content string the
	// template renders with renderMarkdown.
	History []chat.Message

	// Marks maps a History index to the Art 50(2) mark of the reply it
	// shows (this turn's replies only; chat_aimark.go).
	Marks map[int]string

	// Exchanges is History as the page shows it: each question with its
	// steps line and its reply, never the tool results
	// (web-chat-design.md §2.1).
	Exchanges []chatExchange

	// NoticeCount is how many task completion notices History holds; the
	// page's notices poll asks for those after it (web-chat-design.md §5 N6).
	NoticeCount int

	// Pending is the running turn of this browser and view, when there is
	// one: the page shows its message and polls it.
	Pending *chatPending

	// Error, when non-empty, renders an inline banner above the
	// composer. Used for both dispatcher errors and missing
	// configuration (chat-dispatcher unset).
	Error string

	// Disabled is true when no dispatcher is wired; the composer
	// is grayed out and the banner explains the deployment is
	// chat-disabled.
	Disabled bool

	// SessionID is the chat cookie's value, rendered into a hidden
	// form input. The handlers read the cookie only, never that
	// field; the history bucket is chatKey: the cookie, the signed-in
	// person and the request's own view (#480; the earlier comment claimed a
	// form fallback that nothing implements).
	SessionID string

	// ContextTier is the lowercase tier name ("peak" / "good" /
	// "degrading" / "poor") for this session at the moment the
	// page rendered. Empty when the deployment hasn't configured a
	// chatContextBudget — the template hides the badge in that
	// case so a "no signal" deployment matches the legacy chat
	// surface byte-for-byte.
	ContextTier string

	// ContextHeadroomPct is the remaining-budget percentage [0,
	// 100] paired with ContextTier. Surfaced in the badge tooltip
	// so the operator can read the exact number rather than guess
	// from the band's color. Zero when the deployment hasn't
	// configured a budget — same hide-the-badge contract as
	// ContextTier.
	ContextHeadroomPct int
}

// ChatPage handles GET /ui/projects/<id>/chat. Ensures the
// session cookie is set, loads the per-session history, and
// renders the page.
func (s *Server) ChatPage(w http.ResponseWriter, r *http.Request, projectID string) {
	data := s.chatPageData(r, projectID)
	s.ensureChatCookie(w, r, &data)
	// A reload while a turn runs shows its message and resumes polling it
	// (web-chat-design.md §2.4).
	if data.SessionID != "" {
		if v, ok := s.chatTurnRegistry().runningFor(s.chatKey(r, projectID, data.SessionID), projectID); ok {
			data.Pending = &chatPending{Turn: v.ID, Prompt: v.Prompt, Status: v.Status}
		}
	}
	s.renderChat(w, data)
}

// chatPending is a running turn as the page shows it on load.
type chatPending struct {
	Turn, Prompt, Status string
}

// ChatPostMessage handles POST /ui/projects/<id>/chat/messages, the send
// without JavaScript. It starts the same background turn the page's script
// starts (web-chat-design.md §2.2), waits for it, and renders the page, so
// both paths share one validation, the one-turn rule, the drain refusal and
// the deploy-gate count.
func (s *Server) ChatPostMessage(w http.ResponseWriter, r *http.Request, projectID string) {
	// GitHub #491: the dispatcher's status tools put the task's raw
	// last_error and error_message into the model's context, and its answer
	// is shown to the caller; an unscoped caller that is not admin-class gets
	// no turn, decided before the form is read or the dispatcher called.
	if api.ErrorTextAccessFor(r, s.operatorCapability.IsAdminKey) == api.ErrorTextDenied {
		api.RespondProjectScopeRequired(w)
		return
	}
	in, data, status, msg := s.prepareChatTurn(w, r, projectID)
	if status == http.StatusBadRequest && data.ProjectID == "" {
		http.Error(w, msg, status)
		return
	}
	if status != 0 {
		// Disabled: the banner already explains; don't pretend the message landed.
		if !data.Disabled {
			data.Error = msg
		}
		if status == http.StatusNotFound {
			w.WriteHeader(status)
		}
		s.renderChat(w, data)
		return
	}
	in.keepHistory = true
	t, code, _, msg := s.beginChatTurn(r, in)
	if t == nil {
		data.Error = msg
		w.WriteHeader(code)
		s.renderChat(w, data)
		return
	}
	select {
	case <-t.done:
	case <-r.Context().Done():
		return // the browser left; the turn finishes on its own
	}
	v, _ := s.chatTurnRegistry().lookup(t.id, in.historyKey, projectID)
	switch v.State {
	case chatTurnDone:
		for k, vals := range v.Header {
			for _, val := range vals {
				w.Header().Add(k, val)
			}
		}
		data.History, data.Marks = v.History, v.Marks
	default:
		data.History = s.chatStoreFor(projectID).History(in.historyKey)
		data.Marks = nil
		data.Error = v.Error
		if v.State == chatTurnCancelled {
			data.Error = "Stopped."
		}
	}
	s.renderChat(w, data)
}

// renderChat renders the chat page: the history as exchanges, and the
// running turn's pending message, when there is one.
func (s *Server) renderChat(w http.ResponseWriter, data ChatPageData) {
	data.Exchanges = buildChatExchanges(data.History, data.Marks)
	data.NoticeCount = len(chatNotices(data.History))
	s.render(w, "chat.html", data)
}

// chatOperatorView is the web chat's admin-linked check: the one HTTP
// admin-class predicate (auth off, an admin session, or an
// admin.allowed_keys key), as the log panel and the task page use (#480 J3).
func (s *Server) chatOperatorView(r *http.Request) bool {
	return api.IsAdminClassRequest(r, s.operatorCapability.IsAdminKey)
}

// chatPerson is the signed-in person's user id and when this sign-in began;
// empty for an API key or without sign-in.
func chatPerson(r *http.Request) (string, time.Time) {
	id := api.IdentityFromContext(r.Context())
	if id == nil {
		return "", time.Time{}
	}
	uid, _ := id.Extra[auth.ExtraSessionUserID].(string)
	return uid, id.IssuedAt
}

// chatKey is the history key of the request's chat: its view, the signed-in
// person, the project of the checked address and the browser's cookie
// (web-chat-design.md §10, §11).
func (s *Server) chatKey(r *http.Request, projectID, cookie string) string {
	person, _ := chatPerson(r)
	return webchat.HistoryKey(s.chatOperatorView(r), person, projectID, cookie)
}

// claimOldChat moves a chat from before #1445, whose key names no project, to
// key. Its text can be of any project, so only the operator view, which may see
// them all, gets it, on the page of the project its row records
// (web-chat-design.md §11.3). It reports whether a chat moved.
func (s *Server) claimOldChat(r *http.Request, projectID, cookie, key string) bool {
	if s.chatSessionPersister == nil || !s.chatOperatorView(r) {
		return false
	}
	person, since := chatPerson(r)
	claim := func(old string, mine func([]chat.Message, time.Time) bool) bool {
		moved, err := s.chatSessionPersister.Claim(r.Context(), old, key, projectID, mine)
		if err != nil {
			s.logger.Warn().Err(err).Msg("web chat: a chat from before the update could not be moved")
		}
		return moved
	}
	theirs := func([]chat.Message, time.Time) bool { return true }
	if claim(webchat.HistoryKey(true, person, "", cookie), theirs) {
		return true
	}
	if person == "" {
		return false
	}
	// A chat from before #1416 names nobody. It is this person's when its last
	// entry, not a task notice, was written since they signed in, or when nobody
	// else has an account (§10.2).
	return claim(webchat.HistoryKey(true, "", "", cookie), func(history []chat.Message, updated time.Time) bool {
		if len(history) == 0 {
			return false
		}
		if history[len(history)-1].Name != webchat.NoticeName && !since.IsZero() && !updated.Before(since) {
			return true
		}
		return s.onlyOneAccount(r.Context())
	})
}

// onlyOneAccount reports whether the installation has exactly one account.
// Accounts are disabled, never deleted, so then it never had a second one.
func (s *Server) onlyOneAccount(ctx context.Context) bool {
	if s.identityRepo == nil {
		return false
	}
	users, err := s.identityRepo.ListUsers(ctx)
	return err == nil && len(users) == 1
}

// mergeDisclosureIntoHistory prepends the EU AI Act Art 50(1) notice to the
// rendered history when it was served on this turn.
//
// Why this exists. The disclosure reaches the channel through Channel.Send.
// For webchat, Send buffers into channel.Sent() rather than writing to the
// session store — and this handler renders the STORE. So the notice was
// recorded in channel_disclosure_log as served while the human never saw it.
//
// That failure mode is worse than not disclosing: the evidence trail asserts
// an Art 50(1) disclosure that did not reach anyone. Caught by end-to-end
// testing against production on 2026-07-29; unit tests asserted only that
// Send was called, which was true and insufficient.
func mergeDisclosureIntoHistory(history []chat.Message, ch *webchat.Channel, svc *aidisclosure.Service) []chat.Message {
	if svc == nil || ch == nil {
		return history
	}
	notice := svc.Notice().Text
	for _, sent := range ch.Sent() {
		if sent != notice {
			continue
		}
		// Served this turn — render it first, ahead of the user's
		// prompt, so it is the first thing in the conversation.
		return append([]chat.Message{{Role: "assistant", Content: notice}}, history...)
	}
	return history
}

// chatPageData builds the render struct with project info +
// history. Honoured both on GET and on the POST re-render.
func (s *Server) chatPageData(r *http.Request, projectID string) ChatPageData {
	data := ChatPageData{
		Title:       "Chat: " + projectID,
		CurrentPage: "chat", // marks the Ask door, not Manage → Projects (#777)
		ProjectID:   projectID,
		Prefill:     truncateRunes(r.URL.Query().Get("q"), askQuestionMaxRunes),
	}
	if s.chatDispatcher == nil {
		data.Disabled = true
		data.Error = "Chat is not configured on this deployment (no chat dispatcher wired)."
		// GitHub #807: a managed instance's owner fixes this on the
		// model-provider page; the notice says so and links it.
		if s.managedHosting {
			data.Error = "No model is connected yet."
			data.ConnectProvider = true
		}
	}
	if s.projectReg != nil {
		if p := s.projectReg.GetProject(projectID); p != nil {
			data.ProjectName = p.DisplayName
			if data.ProjectName == "" {
				data.ProjectName = p.ID
			}
		}
	}
	cookie, err := r.Cookie(chatSessionCookie)
	if err == nil && cookie.Value != "" {
		data.SessionID = cookie.Value
		store := s.chatStoreFor(projectID)
		key := s.chatKey(r, projectID, data.SessionID)
		data.History = store.History(key)
		if len(data.History) == 0 && s.claimOldChat(r, projectID, data.SessionID, key) {
			data.History = store.History(key)
		}
	}
	// Tier badge: surface the current band + exact headroom for
	// the rendered history. Only fires when the deployment
	// configured a budget — otherwise the template hides the
	// badge and the chat surface matches the legacy byte-for-byte.
	if s.chatContextBudget > 0 {
		used := chatEstimateTokens(data.History)
		tier := chat.TierFromUsage(used, s.chatContextBudget)
		data.ContextTier = tier.String()
		data.ContextHeadroomPct = int(chat.HeadroomPct(used, s.chatContextBudget))
	}
	return data
}

// chatEstimateTokens is the UI-side mirror of webchat's
// estimateTokens helper — same chars/4 heuristic. Pulled here so the
// chat page renderer doesn't need to import the webchat package's
// internal helper (which would couple the package's public API to a
// private estimator detail).
func chatEstimateTokens(msgs []chat.Message) int {
	const charsPerTokenEstimate = 4
	var n int
	for _, m := range msgs {
		n += len(m.Content) / charsPerTokenEstimate
	}
	return n
}

// ensureChatCookie sets the session cookie on the response when
// the request didn't carry one. Idempotent — repeated calls with
// the same request reuse the existing cookie value.
//
// HttpOnly: prevents JS-side fingerprinting / theft. SameSite=Lax:
// blocks cross-site cookie forwarding to limit CSRF surface; the
// POST handler is same-origin in practice. Secure flag NOT set —
// production deployments terminate TLS at a reverse proxy; the
// daemon doesn't know whether the incoming request was upgraded.
// The proxy is responsible for stripping the cookie on non-HTTPS
// flows.
func (s *Server) ensureChatCookie(w http.ResponseWriter, r *http.Request, data *ChatPageData) {
	if data.SessionID != "" {
		return
	}
	id := newChatSessionID()
	if id == "" {
		data.Error = "Chat session could not be created securely."
		data.Disabled = true
		return
	}
	data.SessionID = id
	http.SetCookie(w, &http.Cookie{
		Name:     chatSessionCookie,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		// CodeQL go/cookie-secure-not-set (2026-07-18): Secure only over HTTPS.
		// The daemon serves plain HTTP for the LAN preview and behind a
		// TLS-terminating proxy (see the doc comment above), so an
		// unconditional Secure would drop the cookie there; gate it on the
		// detected scheme instead.
		Secure: uiRequestIsHTTPS(r),
		// 30 days — long enough for an operator to come back to a
		// half-finished investigation across a weekend; short
		// enough that abandoned sessions eventually clear from
		// the in-memory store on browser side.
		MaxAge: retention.WebChatDays * 24 * 3600,
	})
}

// uiRequestIsHTTPS reports whether the request reached the client over HTTPS —
// directly (r.TLS set) or via a trusted TLS-terminating proxy that forwards
// the original scheme in X-Forwarded-Proto (realip.RequestIsHTTPS;
// cloudflare-real-ip-design.md §11, T15). Gates the Secure cookie attribute so
// it is set on real HTTPS without breaking the plain-HTTP LAN preview.
func uiRequestIsHTTPS(r *http.Request) bool {
	return realip.RequestIsHTTPS(r)
}

// chatStoreFor returns the per-project SessionStore, allocating it
// on first use. Stores are project-scoped so two browsers on
// different projects can't accidentally read each other's
// history. The deployment-wide chatContextBudget is stamped onto
// each new store so the per-turn tier computation has the budget
// it needs without re-resolving config on every Load.
func (s *Server) chatStoreFor(projectID string) *webchat.SessionStore {
	s.chatStoresMu.Lock()
	defer s.chatStoresMu.Unlock()
	if s.chatStores == nil {
		s.chatStores = map[string]*webchat.SessionStore{}
	}
	store := s.chatStores[projectID]
	if store == nil {
		store = webchat.NewSessionStore(s.projectReg, projectID)
		store.ContextBudget = s.chatContextBudget
		if s.chatSessionPersister != nil {
			store.SetPersister(s.chatSessionPersister)
		}
		s.chatStores[projectID] = store
	}
	return store
}

// ForgetProjectChats drops a deleted project's chats from memory: a project made
// again under the same id does not inherit them (web-chat-design.md §11.4).
func (s *Server) ForgetProjectChats(projectID string) {
	s.chatStoresMu.Lock()
	defer s.chatStoresMu.Unlock()
	delete(s.chatStores, projectID)
}

// newChatSessionID returns a 32-character hex string suitable
// for use as a cookie value. crypto/rand provides the entropy;
// fallback to time-based on rand failure is intentionally absent
// (a working crypto/rand is required for cookie security).
func newChatSessionID() string {
	var b [16]byte
	if _, err := chatRandRead(b[:]); err != nil {
		// Fail closed. A predictable chat-session cookie can expose
		// another browser's in-memory chat history; no fallback has
		// enough entropy when crypto/rand is unavailable.
		return ""
	}
	return hex.EncodeToString(b[:])
}

// renderDeliverableLinksForWebChat is the web-chat counterpart to
// the telegram bot's renderDeliverableLinks helper. Exposed as a
// function (not a method on Server) so unit tests don't need a
// full Server to exercise it. Reads the project's artifact set
// from the supplied repo and renders the "Produced files:" block
// using the daemon's WebUIBaseURL. Currently unused — the
// dispatcher's web-chat reply doesn't carry produced_files
// metadata back to the handler, so the chat surface relies on
// the operator running a follow-up task to see the file.
// Kept here as the integration point for the eventual streaming/
// event-driven wiring.
func renderDeliverableLinksForWebChat(baseURL, projectID string, names []string) string {
	links := conversation.BuildDeliverableLinks(baseURL, projectID, names)
	return conversation.RenderDeliverableLinks(links)
}
