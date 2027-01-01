package companionpush

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/companionevents"
	"vornik.io/vornik/internal/httpx/urlhost"
	"vornik.io/vornik/internal/persistence"
)

// The subscription phase (GitHub #1115; event-subscriptions design,
// amendment 2026-12-16, section F). Each pass serves every active
// subscription in id order: a gap body first when its cursor fell behind
// retention, then up to passLimit events after its cursor, one POST each,
// the cursor advanced by compare-and-set after each 2xx. A failure stops
// that subscription's pass, so order is kept; there is no per-event
// abandonment: the event at the cursor is retried every pass until it is
// delivered or the subscription has failed for disableAfter and is disabled.

// disableAfter is how long a subscription may fail before it is disabled
// (design section D).
const disableAfter = 7 * 24 * time.Hour

// SubscriptionConfig wires the subscription phase.
type SubscriptionConfig struct {
	Subs   persistence.CompanionSubscriptionRepository
	Events persistence.CompanionEventRepository
	// Key reads a key by id, revoked and expired rows included
	// (APIKeyRepository.GetByID): the phase skips a key that no longer
	// authenticates.
	Key func(ctx context.Context, id string) (*persistence.APIKey, error)
	// Secret resolves a namespace credential ("<ns>/<NAME>") at each send,
	// so a rotated credential reaches a long-lived subscription. Nil: no
	// bearer.
	Secret func(name string) (string, bool)
	// OnResult counts vornik_companion_subscription_push_total: kind is the
	// event kind, "none" for a gap or "skipped" for events the key may not
	// see; result delivered, failed, refused, gap or store_failed. Optional.
	OnResult func(kind, result string)
	// Now is the clock; default time.Now.
	Now func() time.Time
	// Poll is how often Run checks the newest event id and, when it moved,
	// runs the subscription phase (design section F: an event reaches its
	// subscriber promptly). The event writers live in many packages, so a
	// poll of one indexed id replaces a kick from each. Default 5 s.
	Poll time.Duration
	// Leader says whether this node serves the subscriptions. Every node polls
	// the events, so in a cluster each sent every event (GitHub #1539). Nil:
	// it is alone.
	Leader func() bool
}

const defaultEventPoll = 5 * time.Second

// pollInterval is the configured event poll, or the default.
func (sc *SubscriptionConfig) pollInterval() time.Duration {
	if sc.Poll > 0 {
		return sc.Poll
	}
	return defaultEventPoll
}

func (sc *SubscriptionConfig) now() time.Time {
	if sc.Now != nil {
		return sc.Now().UTC()
	}
	return time.Now().UTC()
}

func (sc *SubscriptionConfig) result(kind, result string) {
	if sc.OnResult != nil {
		sc.OnResult(kind, result)
	}
}

// subscriptionPass serves every active subscription once.
func (p *Pusher) subscriptionPass(ctx context.Context) {
	sc := p.cfg.Subscriptions
	if sc == nil || sc.Subs == nil || sc.Events == nil || sc.Key == nil || (sc.Leader != nil && !sc.Leader()) {
		return
	}
	subs, err := sc.Subs.ListByState(ctx, persistence.CompanionSubscriptionActive)
	if errors.Is(err, persistence.ErrMalformedSubscription) {
		// The others are served (#1150 C3-D9); the doctor names the rest.
		p.cfg.Logger.Warn().Err(err).Msg("companion subscriptions: skipped malformed subscriptions")
	} else if err != nil {
		p.cfg.Logger.Warn().Err(err).Msg("companion subscriptions: could not list active subscriptions")
		return
	}
	if len(subs) == 0 {
		return
	}
	floor, err := sc.Events.RetentionFloor(ctx)
	if err != nil {
		p.cfg.Logger.Warn().Err(err).Msg("companion subscriptions: could not read the retention floor")
		return
	}
	for _, sub := range subs {
		if ctx.Err() != nil {
			return
		}
		p.serveSubscription(ctx, sc, sub, floor)
	}
}

// authenticates reports whether key may still authenticate: not revoked,
// not expired.
func authenticates(key *persistence.APIKey, now time.Time) bool {
	return key != nil && key.RevokedAt == nil && (key.ExpiresAt == nil || key.ExpiresAt.After(now))
}

// serveSubscription delivers one subscription's due events.
func (p *Pusher) serveSubscription(ctx context.Context, sc *SubscriptionConfig, sub persistence.CompanionSubscription, floor int64) {
	log := p.cfg.Logger.With().Int64("subscription_id", sub.ID).Logger()
	key, err := sc.Key(ctx, sub.APIKeyID)
	if err != nil {
		if !errors.Is(err, persistence.ErrAPIKeyNotFound) {
			log.Warn().Err(err).Msg("companion subscriptions: could not read the key; skipped this pass")
		}
		return
	}
	// Only an agent admin key subscribes (design section D); a key that no
	// longer authenticates receives nothing until revocation or retention
	// deletes its row.
	if !key.AgentAdmin || !authenticates(key, sc.now()) {
		return
	}
	s := &subscriptionServe{p: p, sc: sc, sub: sub, key: key, log: log,
		allowed: p.cfg.Allowed(key.ProjectID), cursor: sub.Cursor}
	if s.cursor < floor && !s.sendGap(ctx, floor) {
		return
	}
	s.sendEvents(ctx)
}

// kindSkipped counts a failed cursor write past events the key may not see:
// they are of several kinds and none was sent, so it is neither an event kind
// nor a gap's "none" (GitHub #1175 C3-F6).
const kindSkipped = "skipped"

// subscriptionServe is one subscription's state during one pass.
type subscriptionServe struct {
	p       *Pusher
	sc      *SubscriptionConfig
	sub     persistence.CompanionSubscription
	key     *persistence.APIKey
	log     zerolog.Logger
	allowed []netip.Prefix
	token   *string // resolved at the pass's first send
	cursor  int64
}

// post sends one body. The credential is resolved once a pass, and only when
// there is something to send, so a credential that is not sent is logged then
// and not at every poll.
func (s *subscriptionServe) post(ctx context.Context, body []byte) error {
	if s.token == nil {
		t := s.p.subscriptionToken(s.sc, s.sub, s.key)
		s.token = &t
	}
	return s.p.postWithRetry(ctx, s.sub.URL, *s.token, body, s.allowed)
}

// fail counts a failed send, marks the subscription failing, and disables
// it once it has failed for disableAfter.
func (s *subscriptionServe) fail(ctx context.Context, kind string, err error) {
	result := "failed"
	if errors.Is(err, errRefused) {
		result = "refused"
	}
	s.sc.result(kind, result)
	now := s.sc.now()
	if merr := s.sc.Subs.MarkFailing(ctx, s.sub.APIKeyID, now); merr != nil {
		s.log.Warn().Err(merr).Msg("companion subscriptions: could not record the failure")
	}
	s.log.Warn().Err(err).Int64("cursor", s.cursor).Msg("companion subscriptions: not delivered; retried next pass")
	if s.sub.FailingSince == nil || now.Sub(*s.sub.FailingSince) < disableAfter {
		return
	}
	hit, serr := s.sc.Subs.SetState(ctx, s.sub.APIKeyID, persistence.CompanionSubscriptionActive, persistence.CompanionSubscriptionDisabled)
	if serr != nil {
		s.log.Warn().Err(serr).Msg("companion subscriptions: could not disable a subscription failing for 7 days")
	} else if hit {
		s.log.Warn().Time("failing_since", *s.sub.FailingSince).Msg("companion subscriptions: disabled after failing for 7 days; subscribe again to resume")
	}
}

// advance moves the cursor to to by compare-and-set. False: it lost the
// compare-and-set (another node, or a re-subscribe) or the write failed; the
// next pass reads the stored cursor. A failed write is counted store_failed
// under kind (GitHub #1150 C2a-F5), apart from a lost compare-and-set; it is
// not the receiver's failure, so it never counts toward the 7-day disable.
func (s *subscriptionServe) advance(ctx context.Context, to int64, kind string) bool {
	ok, err := s.sc.Subs.AdvanceCursor(ctx, s.sub.APIKeyID, s.cursor, to, s.sc.now())
	if err != nil {
		s.log.Warn().Err(err).Msg("companion subscriptions: could not advance the cursor")
		s.sc.result(kind, "store_failed")
	}
	if err != nil || !ok {
		return false
	}
	s.cursor = to
	return true
}

// sendGap names the window retention deleted after the cursor (design
// section B) once, then resumes at the floor. False: stop this pass.
func (s *subscriptionServe) sendGap(ctx context.Context, floor int64) bool {
	body, _ := json.Marshal(map[string]any{"kind": "gap", "state": "events_lost",
		"from_event_id": s.cursor + 1, "to_event_id": floor})
	if err := s.post(ctx, body); err != nil {
		s.fail(ctx, "none", err)
		return false
	}
	if !s.advance(ctx, floor, "none") {
		return false
	}
	s.sc.result("none", "gap")
	return true
}

// sendEvents posts up to passLimit events after the cursor, in order,
// stopping at the first failure.
func (s *subscriptionServe) sendEvents(ctx context.Context) {
	events, err := s.sc.Events.ReadAfter(ctx, s.cursor, passLimit)
	if err != nil {
		s.log.Warn().Err(err).Msg("companion subscriptions: could not read events")
		return
	}
	// skipTo is the newest event this key may not see, not yet recorded:
	// invisible events advance the cursor too, in one write before the next
	// send or at the end.
	var skipTo int64
	for _, ev := range events {
		if !companionevents.Visible(ev, s.sub.Kinds, s.key) {
			skipTo = ev.ID
			continue
		}
		if skipTo != 0 {
			if !s.advance(ctx, skipTo, kindSkipped) {
				return
			}
			skipTo = 0
		}
		if !s.sendEvent(ctx, ev) {
			return
		}
	}
	if skipTo != 0 {
		s.advance(ctx, skipTo, kindSkipped)
	}
}

// sendEvent posts one event and advances the cursor past it. False: stop
// this pass.
func (s *subscriptionServe) sendEvent(ctx context.Context, ev persistence.CompanionEvent) bool {
	fields := map[string]any{"event_id": ev.ID, "kind": ev.Kind, "state": ev.State, "subject_id": ev.SubjectID}
	if ev.ProjectID != "" {
		fields["project_id"] = ev.ProjectID
	}
	body, _ := json.Marshal(fields)
	if err := s.post(ctx, body); err != nil {
		s.fail(ctx, ev.Kind, err)
		return false
	}
	if !s.advance(ctx, ev.ID, ev.Kind) {
		return false
	}
	s.sc.result(ev.Kind, "delivered")
	return true
}

// postWithRetry is the per-task push's attempt rule: two attempts, none
// after a guard refusal.
func (p *Pusher) postWithRetry(ctx context.Context, url, token string, body []byte, allowed []netip.Prefix) error {
	var err error
	for attempt := 0; attempt < attemptsPerPass; attempt++ {
		if err = p.client.post(ctx, url, token, body, allowed); err == nil || errors.Is(err, errRefused) {
			return err
		}
	}
	return err
}

// subscriptionToken resolves the subscription's bearer at send time: a
// plain token as stored, or the namespace credential token_from names. A
// credential of another namespace, unset, or not a valid header value
// sends no bearer; nor does an http address approved before 2027.1.0, except
// a private one (MaySendBearer, GitHub #1759).
func (p *Pusher) subscriptionToken(sc *SubscriptionConfig, sub persistence.CompanionSubscription, key *persistence.APIKey) string {
	if sub.TokenFrom == "" {
		return ""
	}
	name := strings.TrimPrefix(sub.TokenFrom, "secret://")
	ns, _, ok := strings.Cut(name, "/")
	warn := func(msg string) {
		p.cfg.Logger.Warn().Int64("subscription_id", sub.ID).Str("token_from", sub.TokenFrom).Msg(msg)
	}
	if !ok || ns != key.AgentNamespace {
		warn("companion subscriptions: the credential is not the key's namespace's; sending no bearer")
		return ""
	}
	if !MaySendBearer(sub.URL) {
		p.cfg.Logger.Warn().Int64("subscription_id", sub.ID).Str("class", "not_https").Str("host", urlhost.Of(sub.URL)).
			Str("token_from", sub.TokenFrom).Msg("companion subscriptions: the URL is not https; sending no bearer, subscribe again with an https address")
		return ""
	}
	if sc.Secret == nil {
		return ""
	}
	v, found := sc.Secret(name)
	if !found {
		warn("companion subscriptions: the credential is not set; sending no bearer")
		return ""
	}
	if ValidateNotifyToken(v) != nil {
		warn("companion subscriptions: the credential is not a valid bearer; sending no bearer")
		return ""
	}
	return v
}
