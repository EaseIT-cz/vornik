package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// GitHub #1022: a submission of very many entries is over the limit even when
// its bytes are not.
func TestOverSizeCountsEntries1022(t *testing.T) {
	old := maxSubmissionEntries
	maxSubmissionEntries = 10
	t.Cleanup(func() { maxSubmissionEntries = old })
	dir := t.TempDir()
	for i := 0; i < 11; i++ {
		if err := os.WriteFile(filepath.Join(dir, "f"+strconv.Itoa(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if over, _, err := overSize(dir, 1<<30); err != nil || !over {
		t.Fatalf("11 empty files with a cap of 10: over=%v err=%v", over, err)
	}
}
