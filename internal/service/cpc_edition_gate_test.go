package service

import (
	"slices"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/storage"
)

// stubCPCRepo satisfies persistence.CrossProjectCallRepository via an embedded
// (nil) interface — enough to be a non-nil value for the wiring-gate test; its
// methods are never called here.
type stubCPCRepo struct {
	persistence.CrossProjectCallRepository
}

// TestCrossProjectCallRepo_EditionGated — inter-project orchestration is
// Enterprise-only (editions matrix, CPC row). The container wires the CPC
// ledger only when providers.CrossProject is set; Community gets nil, which
// makes the executor's call_project step fail closed with
// errCrossProjectDisabled and leaves the CPC admin/UI surfaces without a ledger.
func TestCrossProjectCallRepo_EditionGated(t *testing.T) {
	repo := &stubCPCRepo{}

	ee := &Container{providers: ProviderSet{CrossProject: true}, repos: &storage.Repositories{CrossProjectCalls: repo}}
	if ee.crossProjectCallRepo() == nil {
		t.Fatal("Enterprise (CrossProject=true) must wire the CPC ledger")
	}

	ce := &Container{providers: ProviderSet{CrossProject: false}, repos: &storage.Repositories{CrossProjectCalls: repo}}
	if ce.crossProjectCallRepo() != nil {
		t.Fatal("Community (CrossProject=false) must NOT wire the CPC ledger — cross-project orchestration is Enterprise-only")
	}
}

// GitHub #1558: SQLite has stand-ins that fail every call, and the API answered
// 500 with their text. Without a store it answers 503 and says why.
func TestPostgresOnlyStores1558_AreLeftOutOnSQLite(t *testing.T) {
	c := &Container{providers: ProviderSet{CrossProject: true}, repos: &storage.Repositories{
		CrossProjectCalls: &stubCPCRepo{},
		HealingTriggers:   sqlite.NewWorkflowHealingTriggerRepository(nil),
		HealingOverrides:  sqlite.NewWorkflowHealingOverrideRepository(nil),
	}}
	for driver, want := range map[string]bool{"postgres": true, "sqlite": false} {
		c.Config = &config.Config{}
		c.Config.Database.Driver = driver
		if got := []bool{c.crossProjectCallRepo() != nil, c.healingTriggerRepo() != nil, c.healingOverrideRepo() != nil}; !slices.Equal(got, []bool{want, want, want}) {
			t.Errorf("%s: calls, triggers, overrides present = %v, want all %v", driver, got, want)
		}
	}
}
