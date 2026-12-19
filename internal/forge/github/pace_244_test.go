package github

import (
	"os"
	"testing"

	"vornik.io/vornik/internal/forge"
)

// The package's tests share the process-wide gates (internal/forge) and make
// many writes on one installation: they run without the spacing.
func TestMain(m *testing.M) {
	forge.SetWriteSpacing(0)
	os.Exit(m.Run())
}
