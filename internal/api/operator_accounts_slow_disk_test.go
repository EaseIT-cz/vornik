package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

// slowDiskRepo makes an access change as SQLite does on a busy disk: the
// change is committed, and the wait for the disk outlasts the caller's
// deadline. Reads stop at the deadline, as on a real database.
type slowDiskRepo struct{ *accountsStubRepo }

func (m slowDiskRepo) SetUserAccess(ctx context.Context, id, role string, projects []string) error {
	err := m.accountsStubRepo.SetUserAccess(ctx, id, role, projects)
	<-ctx.Done()
	return err
}

func (m slowDiskRepo) ListUsers(ctx context.Context) ([]persistence.UserAdminView, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return m.accountsStubRepo.ListUsers(ctx)
}

type deadlineAudit struct{ *accountsStubAudit }

func (a deadlineAudit) Insert(ctx context.Context, e *persistence.AdminAuditEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.accountsStubAudit.Insert(ctx, e)
}

// Browser lane 2026-12-26: on a busy disk POST /operator/accounts answered 500
// "context deadline exceeded" for an account it had made, without an audit
// entry. A change that was committed is audited and answered as made.
func TestOperatorAccounts_ASlowDiskLosesNoAnswerAndNoAudit(t *testing.T) {
	old := accountChangeTimeout
	accountChangeTimeout = 20 * time.Millisecond
	t.Cleanup(func() { accountChangeTimeout = old })
	repo, audit := newAccountsStubRepo(), &accountsStubAudit{}
	cfg := config.DefaultConfig()
	cfg.Admin = config.AdminConfig{Enabled: true, AllowedKeys: []string{"sk-operator"}}
	s := NewServer(WithLogger(zerolog.Nop()), WithConfig(cfg), WithAdminClassKeys(cfg.Admin),
		WithAccountsService(authz.NewAccounts(slowDiskRepo{repo}, deadlineAudit{audit})))

	rr := httptest.NewRecorder()
	s.OperatorAccounts(rr, accountsReq(http.MethodPost, "/api/v1/operator/accounts", `{"displayName":"Example","role":"admin"}`))
	if rr.Code != http.StatusCreated || strings.Contains(rr.Body.String(), "warning") {
		t.Errorf("create: HTTP %d %s", rr.Code, rr.Body)
	}
	if len(audit.rows) != 1 || audit.rows[0].Action != "account.create" {
		t.Errorf("the audit after a create: %+v", audit.rows)
	}
	if len(repo.users) != 1 {
		t.Fatalf("%d accounts, want 1", len(repo.users))
	}
	for id := range repo.users {
		rr = httptest.NewRecorder()
		s.OperatorAccountItem(rr, accountsReq(http.MethodPost, "/api/v1/operator/accounts/"+id+"/grant", `{"role":"admin"}`))
	}
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "warning") {
		t.Errorf("grant: HTTP %d %s", rr.Code, rr.Body)
	}
	if len(audit.rows) != 2 || audit.rows[1].Action != "account.grant" {
		t.Errorf("the audit after a grant: %+v", audit.rows)
	}
}
