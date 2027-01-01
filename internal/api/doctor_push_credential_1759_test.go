package api

// GitHub #1759: a schedule or an event subscription approved before 2027.1.0
// with an http address goes on pushing without its credential, and only a log
// line said so. The doctor names each. Found at: review, observed at
// integration (the doctor report over stored rows).

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// malformedSubs returns its good rows with ErrMalformedSubscription.
type malformedSubs struct {
	persistence.CompanionSubscriptionRepository
}

func (m malformedSubs) ListByState(ctx context.Context, state string) ([]persistence.CompanionSubscription, error) {
	rows, err := m.CompanionSubscriptionRepository.ListByState(ctx, state)
	if err != nil {
		return nil, err
	}
	return rows, persistence.ErrMalformedSubscription
}

func TestDoctorPushCredentialNotSent_1759(t *testing.T) {
	ctx := context.Background()
	h := &DoctorHandlers{}
	assert.Equal(t, "SKIPPED", h.checkPushCredentialNotSent(ctx).Status)

	subs := sqlite.NewCompanionSubscriptionRepository(sqlitetest.Memory(t).DB)
	put := func(key, state, url, tokenFrom string) {
		t.Helper()
		require.NoError(t, subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: key, URL: url, TokenFrom: tokenFrom, Kinds: []string{"run"}, State: state}))
	}
	schedules := []SchedulePush{
		{ProjectID: "hermes--fin", URL: "https://a.example/p", TokenFrom: "secret://hermes/HA_PUSH"},
		{ProjectID: "hermes--home", URL: "http://192.168.10.7:8123/p", TokenFrom: "secret://hermes/HA_PUSH"},
		{ProjectID: "hermes--open", URL: "http://open.example/p"}, // no credential: nothing is held back
	}
	h.SetCompanionSubscriptions(subs, nil)
	h.SetSchedulePushes(func(context.Context) ([]SchedulePush, error) { return schedules, nil })
	put("k-ok", "active", "https://b.example/p", "secret://codex/PUSH")
	put("k-disabled", "disabled", "http://c.example/p", "secret://codex/PUSH") // sends nothing at all
	put("k-pending", "pending_approval", "http://d.example/p", "secret://codex/PUSH")

	check := h.checkPushCredentialNotSent(ctx)
	assert.Equal(t, "OK", check.Status, check.Items)
	assert.Contains(t, check.Message, "2 schedules and 1 event subscriptions with a credential examined")

	schedules = append(schedules, SchedulePush{ProjectID: "hermes--tax", URL: "http://push.example/path-secret?t=query-secret", TokenFrom: "secret://hermes/HA_PUSH"})
	put("k-http", "active", "http://hook.example/sub-secret", "secret://claude/PUSH")
	check = h.checkPushCredentialNotSent(ctx)
	assert.Equal(t, "WARNING", check.Status)
	assert.Contains(t, check.Message, "https")
	assert.Contains(t, check.Message, "3 schedules and 2 event subscriptions with a credential examined")
	require.Len(t, check.Items, 2)
	joined := strings.Join(check.Items, "\n")
	for _, want := range []string{"hermes--tax", "push.example", "namespace claude", "hook.example"} {
		assert.Contains(t, joined, want)
	}
	for _, never := range []string{"path-secret", "query-secret", "sub-secret", "HA_PUSH", "PUSH"} {
		assert.NotContains(t, joined+check.Message, never)
	}

	// Rows that do not parse were not examined, and the check says so.
	h.SetCompanionSubscriptions(malformedSubs{subs}, nil)
	check = h.checkPushCredentialNotSent(ctx)
	assert.Len(t, check.Items, 2)
	assert.Contains(t, check.Message, "companion_subscriptions")

	// Subscriptions that are not wired are said to be unexamined.
	h.SetCompanionSubscriptions(nil, nil)
	assert.Contains(t, h.checkPushCredentialNotSent(ctx).Message, "event subscriptions are not wired")

	h.SetSchedulePushes(func(context.Context) ([]SchedulePush, error) { return nil, errors.New("no registry") })
	assert.Equal(t, "ERROR", h.checkPushCredentialNotSent(ctx).Status, "a list that could not be read is never OK")
}
