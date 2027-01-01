package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"vornik.io/vornik/internal/agentadmin"
)

// Upgrade test 2026-12-26: a change whose file an operator edited while it
// waited is refused at its approval, before anything is written. It left the
// assistant's connections marked as busy for good: every later approval of a
// connection or a credential failed with "account transition is busy or stale".
func TestApprovalAfterAHandEditBlocksNothing(t *testing.T) {
	f := newAgentAdminFixture(t)
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"})
	addAPI := func(name, credential string) agentadmin.Result {
		return f.do(agentadmin.VerbAddAPI, map[string]any{"project": "finance", "name": name, "base_url": "https://" + name + ".example.com/v1",
			"auth": map[string]any{"credential": credential, "prefix": "Bearer "}, "methods": []string{"GET"}})
	}
	waiting := addAPI("ledger", "LEDGER_KEY")
	path := filepath.Join(f.cfgDir, "configs", "projects", "hermes--finance.yaml")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("# checked by the operator\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := f.c.repos.ApproverDevices.GetRequest(context.Background(), waiting.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.c.approverDeviceService().Decide(context.Background(), f.device, req.ID, req.RenderedSHA256, true); err == nil {
		t.Fatal("the change was applied over the operator's edit")
	}
	if busy, _, err := (accountRecovery{f.c}).ListBusy(context.Background()); err != nil || len(busy) != 0 {
		t.Errorf("still busy: %+v, %v", busy, err)
	}
	f.approve(addAPI("bank", "BANK_KEY"))
}
