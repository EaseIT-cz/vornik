//go:build unix

package executor_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1591, found by the 2027.1.0 review: a container can leave a link to a
// file of the host, or a pipe, in place of its result file. The daemon read the
// host file, and its text became the step's error; a pipe held the step for
// ever.
func TestResult1591_TheStepsResultIsOnlyARegularFileOfItsFolder(t *testing.T) {
	const secret = "HOST-ONLY-1591"
	host := filepath.Join(t.TempDir(), "host.txt")
	require.NoError(t, os.WriteFile(host, []byte(secret), 0o600))
	for name, leaves := range map[string]func(string) error{
		"a link to a host file": func(dir string) error { return os.Symlink(host, filepath.Join(dir, "result.json")) },
		"a pipe":                func(dir string) error { return syscall.Mkfifo(filepath.Join(dir, "result.json"), 0o600) },
		"a file over the limit": func(dir string) error {
			p := filepath.Join(dir, "result.json")
			if err := os.WriteFile(p, []byte(secret), 0o600); err != nil {
				return err
			}
			return os.Truncate(p, 65<<20) // sparse
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newAbortWorld(t, "recovers", recoveryQuestion, nil, func(w *abortWorld) { w.leaves = leaves })
			w.waits("t1", persistence.TaskStatusAwaitingInput)
			stored := w.everyStoredText()
			require.NotContains(t, stored, secret)
			require.Contains(t, stored, "result file was not accepted", "the step says why it failed")
		})
	}
}

// everyStoredText is all the database holds, as text.
func (w *abortWorld) everyStoredText() string {
	w.t.Helper()
	names, err := w.db.QueryContext(w.ctx, `SELECT name FROM sqlite_master WHERE type='table' AND sql NOT LIKE '%VIRTUAL%'`)
	require.NoError(w.t, err)
	var tables []string
	for names.Next() {
		var n string
		require.NoError(w.t, names.Scan(&n))
		tables = append(tables, n)
	}
	require.NoError(w.t, names.Close())
	var all strings.Builder
	for _, n := range tables {
		rows, err := w.db.QueryContext(w.ctx, `SELECT * FROM "`+n+`"`)
		require.NoError(w.t, err)
		cols, _ := rows.Columns()
		for rows.Next() {
			vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			require.NoError(w.t, rows.Scan(ptrs...))
			for _, v := range vals {
				if b, ok := v.([]byte); ok {
					v = string(b)
				}
				_, _ = fmt.Fprintln(&all, v)
			}
		}
		require.NoError(w.t, rows.Err())
		require.NoError(w.t, rows.Close())
	}
	return all.String()
}
