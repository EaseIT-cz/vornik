package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

type errPushRepo struct {
	persistence.ApproverPushRepository
}

func (errPushRepo) ListActivePushSubscriptions(context.Context) ([]persistence.ApproverPushSubscriptionRow, error) {
	return nil, errors.New("db down")
}

func Test1650ApproverDevicesPushReadFails(t *testing.T) {
	h := NewDoctorHandlers(nil)
	h.SetApproverDevices(countDevices{n: 1}, true)
	h.SetApproverPush(errPushRepo{})
	m := &memAgentSecrets{}
	_ = m.Upsert(context.Background(), persistence.AgentSecretRow{Namespace: "hermes", Name: "X", Kind: "secret",
		Ciphertext: []byte{1}, Nonce: []byte{1}, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	h.SetAgentSecretStore(m, "")
	got := h.checkApproverDevices(context.Background(), false)
	if got.Status == "OK" {
		t.Fatalf("push list error -> not OK, got %+v", got)
	}
	if got.Status != "WARNING" {
		t.Fatalf("push list error -> WARNING, got %q", got.Status)
	}
}
