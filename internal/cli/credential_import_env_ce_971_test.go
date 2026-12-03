package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/version"
)

// GitHub #971 (operator decision 2026-12-03: the operator credential store
// is an Enterprise Edition feature). Found at production (operator, CE
// 2026.12.0): import-env planned moves without naming the edition, and
// --apply then had every name refused. On Community it says so up front,
// in the dry run too, and --apply stores and changes nothing. Lower because:
// the verb decides before any request; a CE daemon adds only the refusal it
// no longer reaches.
func TestImportEnv971_CommunitySaysTheStoreIsEnterprise(t *testing.T) {
	cfg, secrets := importEnvFixture(t)
	before, _ := os.ReadFile(filepath.Join(secrets, "chat.env"))
	saved := edition
	t.Cleanup(func() { edition = saved; credentialImportEnvApply = false; credentialImportEnvConfig = "" })
	edition = version.EditionCommunity
	credentialImportEnvConfig = cfg

	for _, apply := range []bool{false, true} {
		credentialImportEnvApply = apply
		var out bytes.Buffer
		credentialImportEnvCmd.SetOut(&out)
		err := credentialImportEnvCmd.RunE(credentialImportEnvCmd, nil)
		if !strings.Contains(out.String(), "Enterprise Edition") {
			t.Fatalf("apply=%v: no edition note: %s", apply, out.String())
		}
		if apply && err == nil {
			t.Fatal("--apply on Community must fail")
		}
		if !apply && err != nil {
			t.Fatalf("dry run: %v", err)
		}
	}
	after, _ := os.ReadFile(filepath.Join(secrets, "chat.env"))
	if !bytes.Equal(before, after) {
		t.Fatal("an env file changed on Community")
	}
}
