package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1669: the scrubber of an owner's export was tested by itself, and
// nothing showed that an export calls it. (A restore of files, workspaces and
// secrets is journey 4: test/e2e/journeys/backup_test.go.)
func TestStageWorkspaces_OnlyAnExportLeavesCredentialsOut_1669(t *testing.T) {
	const token = "ghp_remote0123456789abcdefghijABCDEFGHIJ"
	src := t.TempDir()
	for name, body := range map[string]string{
		"shop/.env":        "TOKEN=" + token + "\n",
		"shop/.git/config": "[remote \"origin\"]\n\turl = https://x-access-token:" + token + "@github.com/acme/repo.git\n",
		"shop/README.md":   "keep me\n",
	} {
		p := filepath.Join(src, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	}
	holding := func(root string) (names []string) {
		require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			if strings.Contains(string(b), token) {
				rel, _ := filepath.Rel(root, p)
				names = append(names, rel)
			}
			return err
		}))
		return names
	}
	all := []string{"shop/.env", "shop/.git/config"}
	for _, export := range []bool{true, false} {
		staging := t.TempDir()
		out, err := captureStdoutFunc(t, func() error { return stageWorkspaces(src, "", staging, export) })
		require.NoError(t, err, out)
		staged := filepath.Join(staging, "workspaces")
		readme, err := os.ReadFile(filepath.Join(staged, "shop/README.md"))
		require.NoError(t, err)
		require.Equal(t, "keep me\n", string(readme))
		if export {
			require.Empty(t, holding(staged))
			require.Contains(t, out, "workspace credentials left out: 1 file(s) removed, 1 git remote config(s)")
		} else {
			require.Equal(t, all, holding(staged), "the owner's own backup is complete")
		}
	}
	require.Equal(t, all, holding(src), "the workspaces themselves are not touched")
}
