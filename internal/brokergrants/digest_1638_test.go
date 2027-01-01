package brokergrants_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1638 (found at review): Digest must continue past a grant whose
// AdvanceDigest fails, still notify for the counts it took, and return a
// joined error naming the failing grant.
type failingDigestRepo struct {
	persistence.BrokerGrantRepository
	firstErr error
}

func (f *failingDigestRepo) DigestDue(_ context.Context, _, _ time.Time) ([]*persistence.BrokerStandingGrant, error) {
	return []*persistence.BrokerStandingGrant{
		{ID: "grant-first", Namespace: "ns1", DigestThrough: time.Now().UTC().Add(-2 * time.Hour)},
		{ID: "grant-second", Namespace: "ns1", DigestThrough: time.Now().UTC().Add(-2 * time.Hour)},
	}, nil
}

func (f *failingDigestRepo) AdvanceDigest(_ context.Context, id string, _, _ time.Time) (int, bool, error) {
	if id == "grant-first" {
		return 0, false, f.firstErr
	}
	return 3, true, nil
}

func TestDigest_ContinuesAfterAdvanceErrorAndNotifies_1638(t *testing.T) {
	e := newEnv(t)
	boom := errors.New("digest advance failed")
	svc := e.rebuild(&failingDigestRepo{BrokerGrantRepository: e.grants, firstErr: boom})
	var notified []int
	svc.SetNotify(func(_ context.Context, _ string, n int) { notified = append(notified, n) })
	err := svc.Digest(e.ctx)
	if !errors.Is(err, boom) {
		t.Fatalf("Digest err = %v, want the wrapped advance error", err)
	}
	if !strings.Contains(fmt.Sprint(err), "grant-first") {
		t.Fatalf("Digest err %v does not name grant-first", err)
	}
	if len(notified) != 1 || notified[0] != 3 {
		t.Fatalf("notify calls = %v, want one call with 3", notified)
	}
}
