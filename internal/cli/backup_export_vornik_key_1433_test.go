package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1433: a readable export holds no Vornik key: not in a note, nor in
// the configuration, also in a field whose name does not tell.
func TestBackupExport_VornikKey_1433(t *testing.T) {
	const tail = "Ab3-Cd5_Ef7Gh9Ij1Kl3Mn5Op7Qr9StU" // made up
	det, err := exportDetector()
	if err != nil {
		t.Fatal(err)
	}
	if got := string(scrubText(det, []byte("use sk-vornik-ops."+tail+" here"))); got != "use [REDACTED:vornik_api_key] here" {
		t.Errorf("note: %q", got)
	}
	src, dst := filepath.Join(t.TempDir(), "in.yaml"), filepath.Join(t.TempDir(), "out.yaml")
	if err := os.WriteFile(src, []byte("api:\n  api_keys:\n    - sk-swarmd-ops."+tail+"\nnote: see sk-vornik-ops."+tail+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := redactYAMLFile(src, dst); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), tail) {
		t.Errorf("the exported configuration holds a key:\n%s", out)
	}
}
