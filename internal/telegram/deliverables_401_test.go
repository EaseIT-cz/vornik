package telegram

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
)

// bot401 is a bot whose task t1 made a report and a ledger under a workflow
// that sends the named file. texts and files are what Telegram received.
func bot401(t *testing.T, named string, opts ...BotOption) (bot *Bot, texts, files *[]string) {
	t.Helper()
	var mu sync.Mutex
	texts, files = &[]string{}, &[]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/sendDocument") {
			*files = append(*files, string(body))
		} else {
			*texts = append(*texts, string(body))
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"message_thread_id":7}}`))
	}))
	t.Cleanup(server.Close)
	snapshot, err := json.Marshal(&registry.Workflow{ID: "wf", Deliverables: []string{named}})
	require.NoError(t, err)
	bot = newTestBotWithForum(t, server, append([]BotOption{
		WithArtifactRepository(&stubArtifactRepo{rows: []*persistence.Artifact{
			{ID: "a1", Name: "ledger.json", StoragePath: writeTempArtifact(t, "ledger.json", "LEDGERBODY"), ArtifactClass: persistence.ArtifactClassOutput},
			{ID: "a2", Name: "report.md", StoragePath: writeTempArtifact(t, "report.md", "REPORTBODY"), ArtifactClass: persistence.ArtifactClassOutput},
		}}),
		WithExecutionRepository(&mocks.MockExecutionRepository{GetByTaskIDFunc: func(context.Context, string) (*persistence.Execution, error) {
			return &persistence.Execution{WorkflowSnapshot: snapshot}, nil
		}}),
	}, opts...)...)
	return bot, texts, files
}

// check401 asserts what a person got: the report alone with a count, or, when
// no file matches, nothing and the reason.
func check401(t *testing.T, named string, texts, files []string) {
	t.Helper()
	all := strings.Join(texts, "\n")
	require.NotContains(t, all, "ledger")
	if named == "report.md" {
		require.Len(t, files, 1)
		require.Contains(t, files[0], "REPORTBODY")
		require.Contains(t, all, "1 other file was not sent")
		return
	}
	require.Empty(t, files)
	require.Contains(t, all, "Task t1 made none of the files its workflow sends. 2 other files")
}

// GitHub #401: a watching chat and a forum topic get only the named files.
func TestTelegram401_SendsOnlyTheNamedFiles(t *testing.T) {
	task := &persistence.Task{ID: "t1", ProjectID: "p", Status: persistence.TaskStatusCompleted}
	for _, named := range []string{"report.md", "other.md"} {
		t.Run("watcher "+named, func(t *testing.T) {
			bot, texts, files := bot401(t, named)
			bot.watcherRepo = &stubWatcherRepo{getFn: func(context.Context, string) ([]int64, error) { return []int64{111}, nil }}
			bot.verbosity = map[int64]string{111: "full"}
			bot.NotifyTaskCompleted(context.Background(), task, true, "done")
			check401(t, named, *texts, *files)
		})
		t.Run("topic "+named, func(t *testing.T) {
			bot, texts, files := bot401(t, named, WithForumChatID(-1, 0), WithTelegramThreadRepository(newStubThreadRepo()))
			require.True(t, bot.notifyForumThread(context.Background(), task, true, "done"))
			check401(t, named, *texts, *files)
		})
	}
}

// A task that waits for an answer may still make its file.
func TestTelegram401_AWaitingTaskHasNotFailedToMakeItsFile(t *testing.T) {
	bot, _, _ := bot401(t, "other.md")
	got := bot.formatTaskEvent(context.Background(), &persistence.Task{ID: "t1", Status: persistence.TaskStatusAwaitingInput}, true, "", false)
	require.NotContains(t, got, "made none")
	require.Contains(t, got, "2 other files")
}

// The turn that lets the assistant answer lists the same files.
func TestTelegram401_TheAssistantsTurnListsTheNamedFiles(t *testing.T) {
	bot, _, _ := bot401(t, "report.md")
	turn := bot.composeSyntheticTurn(context.Background(), []taskOutcome{{task: &persistence.Task{ID: "t1"}, success: true}})
	require.Contains(t, turn, "Produced 1 artifact(s)")
	require.Contains(t, turn, "report.md")
	require.NotContains(t, turn, "ledger")
	require.Contains(t, turn, "1 other file was not sent")
}
