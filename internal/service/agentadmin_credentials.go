package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"unicode"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/persistence"
)

// enterCredential is the credential_slot value entry (design §8.2; plan
// P4.2). Decide first, then store: the value rides the decision's context
// into the slot's effect (slotEffect), which stores it. A refused decision
// stores nothing; a store that fails after the decision is a permanent
// effect failure, recorded on the request by the device service (review
// 20261002-a5d8 F3: before this, the effect was a no-op that marked the
// request applied, so a later failure could not be recorded). The value is
// never logged and never placed in an error.
func (s *agentAdminService) enterCredential(ctx context.Context, d *approverdevice.Device, r persistence.AgentApprovalRequestRow, shownSHA string, value []byte) (paused int, err error) {
	pl, paused, err := s.decideAndStoreCredential(ctx, d, r, shownSHA, value)
	if err != nil {
		return paused, err
	}
	// Now reachable: list the servers that waited for this credential and
	// file their tools approval (plan P4.3). Detached: a listing takes up to
	// listToolsTimeout and the phone is waiting on this page.
	bg := context.WithoutCancel(ctx)
	s.background(func() { s.afterCredentialStored(bg, pl.Slot.Namespace, pl.Slot.Name) })
	return paused, nil
}

// decideAndStoreCredential is enterCredential without the detached tools
// listing it schedules after: the checks, the decision and the store. The
// device's connector confirm calls it alone, and approves the tools itself
// in order (design §19.14.8 item 5e; review-20261013-99c9 F1). paused is how
// many standing approvals the entry paused.
func (s *agentAdminService) decideAndStoreCredential(ctx context.Context, d *approverdevice.Device, r persistence.AgentApprovalRequestRow, shownSHA string, value []byte) (pl approvalPayload, paused int, err error) {
	if r.Kind != persistence.ApprovalKindCredentialSlot {
		return pl, 0, approverdevice.ErrNotDecidable
	}
	if json.Unmarshal(r.Rendered, &pl) != nil || pl.Slot == nil || pl.Slot.Namespace != r.Namespace || pl.Slot.Kind != agentadmin.CredentialSecret {
		return pl, 0, approverdevice.ErrNotDecidable // an OAuth slot is filled by its sign-in only
	}
	if !credentialValueAcceptable(value) {
		return pl, 0, approverdevice.ErrNotDecidable
	}
	err = s.devices.Decide(context.WithValue(ctx, enteredValueKey{}, enteredValue{value: value, paused: &paused}), d, r.ID, shownSHA, true)
	if errors.Is(err, approverdevice.ErrPermanent) {
		return pl, paused, approverdevice.ErrValueNotStored
	}
	return pl, paused, err
}

// credentialValueAcceptable is the value check a credential entry applies:
// present, bounded, and not only whitespace or invisible characters.
func credentialValueAcceptable(value []byte) bool {
	return len(value) > 0 && len(value) <= approverdevice.MaxValueBytes && credentialHasVisibleContent(value)
}

func credentialHasVisibleContent(value []byte) bool {
	for _, r := range string(value) {
		if unicode.IsPrint(r) && !unicode.IsSpace(r) && !unicode.In(r, unicode.Cf) {
			return true
		}
	}
	return false
}

// enteredValueKey carries a typed value from the page into the slot effect.
type enteredValueKey struct{}

// enteredValue is that value, and where the effect says how many standing
// approvals it paused.
type enteredValue struct {
	value  []byte
	paused *int
}

// oauthCompletionKey carries a sign-in's callback into the slot effect.
type oauthCompletionKey struct{}

type oauthCompletion struct {
	complete func(ctx context.Context) error
}

// slotEffect is the credential_slot effect: it stores what the decision
// carried. Without it (a re-apply after a crash: the value was never
// persisted, by design) the request fails with "ask again".
func (s *agentAdminService) slotEffect(ctx context.Context, r persistence.AgentApprovalRequestRow) error {
	var pl approvalPayload
	if json.Unmarshal(r.Rendered, &pl) != nil || pl.Slot == nil {
		return fmt.Errorf("%w: the request does not name its credential", approverdevice.ErrPermanent)
	}
	switch pl.Slot.Kind {
	case agentadmin.CredentialSecret:
		entered, ok := ctx.Value(enteredValueKey{}).(enteredValue)
		if !ok {
			return fmt.Errorf("%w: the value was not received; ask again", approverdevice.ErrPermanent)
		}
		n, err := s.storeCredential(ctx, pl, r.DecidedByDevice, entered.value)
		*entered.paused = n
		if err != nil {
			s.c.Logger.Error().Str("request_id", r.ID).Str("credential", pl.Slot.Namespace+"/"+pl.Slot.Name).
				Str("cause", errorKind(err)).Msg("agent credential: approved, but the value was not stored")
			return fmt.Errorf("%w: the value could not be stored; ask again", approverdevice.ErrPermanent)
		}
	case agentadmin.CredentialOAuth:
		done, ok := ctx.Value(oauthCompletionKey{}).(oauthCompletion)
		if !ok {
			return fmt.Errorf("%w: the sign-in was not received; ask again", approverdevice.ErrPermanent)
		}
		if err := done.complete(ctx); err != nil {
			s.c.Logger.Error().Err(err).Str("request_id", r.ID).Str("server", pl.Slot.Server).Msg("agent oauth: approved, but the sign-in did not complete")
			return fmt.Errorf("%w: the sign-in did not complete; ask again", approverdevice.ErrPermanent)
		}
	default:
		return fmt.Errorf("%w: unknown credential kind", approverdevice.ErrPermanent)
	}
	return nil
}

// storeCredential pauses the namespace's standing approvals, then stores the
// value. paused counts them, also when the value was not stored after.
func (s *agentAdminService) storeCredential(ctx context.Context, pl approvalPayload, deviceID string, value []byte) (paused int, err error) {
	st, err := s.c.secretStoreForWrite()
	if err != nil {
		return 0, err
	}
	row, err := st.PreparePut(pl.Slot.Namespace, pl.Slot.Name, "secret", value, deviceID)
	if err != nil {
		return 0, err
	}
	ticket, err := s.c.beginAccountTransitionWhenFree(ctx, persistence.AccountNamespaceScope(pl.Slot.Namespace), "static-credential")
	if err != nil {
		return 0, err
	}
	if paused, err = s.c.suspendNamespaceGrants(ctx, pl.Slot.Namespace); err != nil {
		return paused, keepBusy{err} // design §22.2.16, review 663b: busy for controlled recovery
	}
	err = s.c.repos.AccountTransitions.Finish(ctx, ticket, persistence.AccountPublication{Secret: row})
	s.c.settleDatabaseTransition(ctx, ticket, err, "static-credential")
	return paused, err
}

// errorKind names an error's class without its text, which a lower layer
// could have built from the value.
func errorKind(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "timeout"
	case errors.Is(err, persistence.ErrAccountTransition):
		return "another change was not finished"
	default:
		return fmt.Sprintf("%T", err)
	}
}
