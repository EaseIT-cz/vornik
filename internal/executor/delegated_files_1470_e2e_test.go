package executor_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1470: a step changed project files and handed work to a sub-task. The
// parent then went on in a new, clean worktree without doing that step again, so
// the step's own files were gone. Real: scheduler, executor, git, SQLite.
func TestDelegated1470_TheStepsOwnFilesAreKept(t *testing.T) {
	gitHome1470(t)
	root := t.TempDir()
	w := newResumeWorldIn(t, root, "splits2")
	w.waits(persistence.TaskStatusCompleted)
	require.Equal(t, 1, w.ran("splitter"), "the step that delegated is not done again")
	for _, role := range []string{"splitter", "kid", "last"} {
		_, err := os.Stat(filepath.Join(root, "p1", role+".txt"))
		require.NoError(t, err, "the file of %s is not in the project", role)
	}
	require.Len(t, w.saw["last"], 2, "the step after the sub-task works with both files")
}

func gitHome1470(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = t\n\temail = t@t\n"), 0o644))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
}

// When those files cannot be merged, the task goes on and its conversation says
// where they are.
func TestDelegated1470_AFailedMergeIsSaid(t *testing.T) {
	gitHome1470(t)
	root := t.TempDir()
	w := newResumeWorldIn(t, root, "splits2", "splitter", "kid")
	w.started("splitter", 1)
	// Somebody else's uncommitted file stands where the merge must write.
	require.NoError(t, os.WriteFile(filepath.Join(root, "p1", "splitter.txt"), []byte("mine"), 0o644))
	w.release("splitter")
	require.Contains(t, systemNote(w), "refs/vornik/preserved/t1/")
	b, err := os.ReadFile(filepath.Join(root, "p1", "splitter.txt"))
	require.NoError(t, err)
	require.Equal(t, "mine", string(b))
	// Until it is gone no merge into the project is possible, the sub-task's neither.
	require.NoError(t, os.Remove(filepath.Join(root, "p1", "splitter.txt")))
	w.release("kid")
	w.waits(persistence.TaskStatusCompleted)
}

// systemNote waits for the system's message in the task's conversation.
func systemNote(w *resumeWorld) string {
	w.t.Helper()
	var note string
	require.Eventually(w.t, func() bool {
		msgs, err := w.msgs.List(w.ctx, persistence.TaskMessageFilter{TaskID: "t1"})
		require.NoError(w.t, err)
		for _, m := range msgs {
			if m.AuthorKind == persistence.TaskMessageAuthorSystem {
				note = m.Content
			}
		}
		return note != ""
	}, 20*time.Second, 5*time.Millisecond, "the task's conversation has no message of the system")
	return note
}

// GitHub #1562: the same when the lead stops to ask a person. The error of the
// merge was dropped, and the next run started without the files.
func TestHandoff1562_AFailedMergeIsSaid(t *testing.T) {
	gitHome1470(t)
	root := t.TempDir()
	w := newResumeWorldIn(t, root, "asks", "lead")
	w.started("lead", 1)
	require.NoError(t, os.WriteFile(filepath.Join(root, "p1", "lead.txt"), []byte("mine"), 0o644))
	w.release("lead")
	w.waits(persistence.TaskStatusAwaitingInput)
	require.Contains(t, systemNote(w), "refs/vornik/preserved/t1/")
	require.Equal(t, persistence.ExecutionStatusCompleted, w.newest().Status)
}
