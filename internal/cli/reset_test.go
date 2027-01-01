package cli

import (
	"strings"
	"testing"
)

// GitHub #1525, found at review: `vornikctl reset` said "Reset complete" and
// exited 0, and had removed nothing.
func TestResetDoesNotClaimWhatItDidNotDo(t *testing.T) {
	rootCmd.SetArgs([]string{"reset", "--force"})
	t.Cleanup(func() { rootCmd.SetArgs(nil) })
	out, err := captureStdoutFn(t, rootCmd.Execute)
	if err == nil {
		t.Fatalf("exit 0, although nothing was reset:\n%s", out)
	}
	if strings.Contains(out, "complete") || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("it does not say that nothing was changed: %v\n%s", err, out)
	}
}
