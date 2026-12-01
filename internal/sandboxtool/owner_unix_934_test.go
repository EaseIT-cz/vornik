package sandboxtool

import (
	"os"
	"syscall"
	"testing"
)

func ownerOf(t *testing.T, st os.FileInfo) int {
	t.Helper()
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		t.Skip("no unix owner on this platform")
	}
	return int(sys.Uid)
}
