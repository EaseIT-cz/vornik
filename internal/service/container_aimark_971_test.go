package service

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/storage"
)

// GitHub #971 (Art 50 design §14.12). Found at production (operator, CE
// 2026.12.0: doctor said marking was off and to "store any credential",
// which Community cannot do). The signing key is created at the first
// start, so output is marked on both editions.
func TestAIMarker971_AFreshInstallCreatesTheKeyAndMarks(t *testing.T) {
	db := sqlitetest.Memory(t)
	c := &Container{ConfigPath: filepath.Join(t.TempDir(), "config.yaml"), Logger: zerolog.Nop()}
	c.repos = &storage.Repositories{AgentSecrets: sqlite.NewAgentSecretRepository(db.DB), AIOutputMarks: sqlite.NewAIOutputMarkRepository(db.DB)}
	if c.aiMarker() == nil {
		t.Fatal("a fresh install builds no marker")
	}
	fi, err := os.Stat(c.storeKeyPath())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("store.key: %v, mode %v", err, fi)
	}
}

// Credential rows exist but no key: creating one would open none of them, so
// nothing is created and marking stays off (logged).
func TestAIMarker971_RowsWithoutAKeyCreateNothing(t *testing.T) {
	db := sqlitetest.Memory(t)
	var buf bytes.Buffer
	c := &Container{ConfigPath: filepath.Join(t.TempDir(), "config.yaml"), Logger: zerolog.New(&buf)}
	c.repos = &storage.Repositories{AgentSecrets: &countingSecrets{n: 2}, AIOutputMarks: sqlite.NewAIOutputMarkRepository(db.DB)}
	if c.aiMarker() != nil {
		t.Fatal("a marker was built over rows whose key is missing")
	}
	if _, err := os.Stat(c.storeKeyPath()); !os.IsNotExist(err) {
		t.Fatalf("a key was created: %v", err)
	}
}

// Two racing creators make one key (review 1bf9 F6).
func TestAIMarker971_RacingCreatorsMakeOneKey(t *testing.T) {
	db := sqlitetest.Memory(t)
	c := &Container{ConfigPath: filepath.Join(t.TempDir(), "config.yaml"), Logger: zerolog.Nop()}
	c.repos = &storage.Repositories{AgentSecrets: sqlite.NewAgentSecretRepository(db.DB)}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) { defer wg.Done(); _, errs[i] = c.secretStoreForWrite() }(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("errors: %v", errs)
	}
	first, _ := os.ReadFile(c.storeKeyPath())
	if _, err := c.secretStoreForWrite(); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(c.storeKeyPath()); !bytes.Equal(first, again) || len(first) == 0 {
		t.Fatal("the key changed or is empty")
	}
}

// No config path: nothing is written into the working directory.
func TestAIMarker971_NoConfigPathCreatesNoKey(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	db := sqlitetest.Memory(t)
	c := &Container{Logger: zerolog.Nop()}
	c.repos = &storage.Repositories{AgentSecrets: sqlite.NewAgentSecretRepository(db.DB), AIOutputMarks: sqlite.NewAIOutputMarkRepository(db.DB)}
	_ = c.aiMarker()
	if _, err := os.Stat(filepath.Join(dir, "secrets")); !os.IsNotExist(err) {
		t.Fatalf("a secrets dir was created in the working directory: %v", err)
	}
}

// The doctor's edition signal follows the admin-suite provider, which wires
// the operator credential store's API (review 49df F1).
func TestOperatorCredentialStoreAvailable971(t *testing.T) {
	ce := &Container{}
	if ce.operatorCredentialStoreAvailable() {
		t.Fatal("a container without the admin provider reports the store")
	}
	ee := &Container{}
	ee.providers.Admin = true
	if !ee.operatorCredentialStoreAvailable() {
		t.Fatal("a container with the admin provider does not report the store")
	}
}
