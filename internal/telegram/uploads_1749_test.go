package telegram

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/conversation"
)

// GitHub #1749 (audit #1697): a file from Telegram was stored under its name
// alone, and every photo is named photo.jpg. A second person's photo replaced
// the first one's before the first turn had read it.

// photoAPI1749 serves the bytes "picture <file id>".
type photoAPI1749 struct{}

func (photoAPI1749) RoundTrip(r *http.Request) (*http.Response, error) {
	body := `{"ok":true,"result":{"message_id":1}}`
	if strings.HasSuffix(r.URL.Path, "/getFile") {
		body = fmt.Sprintf(`{"ok":true,"result":{"file_path":"photos/%s"}}`, r.URL.Query().Get("file_id"))
	} else if _, id, ok := strings.Cut(r.URL.Path, "/photos/"); ok {
		body = "picture " + id
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// kept1749 keeps the turns it is given, as a turn that waits does.
type kept1749 struct {
	mu   sync.Mutex
	msgs []conversation.ChannelMessage
}

func (k *kept1749) Receive(_ context.Context, m conversation.ChannelMessage) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.msgs = append(k.msgs, m)
	return nil
}

func (k *kept1749) all() []conversation.ChannelMessage {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]conversation.ChannelMessage(nil), k.msgs...)
}

func bot1749(t *testing.T) (*Bot, *kept1749, string, string) {
	t.Helper()
	tmp, workspace := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", tmp)
	bot := newBot497(t, newTelegramRecorder(t), WithHTTPClient(&http.Client{Transport: photoAPI1749{}}), WithProjectWorkspacePath(workspace))
	turns := &kept1749{}
	bot.SetReceiver(turns)
	return bot, turns, tmp, workspace
}

// send1749 sends a file and returns its turn.
func send1749(t *testing.T, bot *Bot, turns *kept1749, chatID, messageID int64, fileID, name string) conversation.ChannelMessage {
	t.Helper()
	before := len(turns.all())
	require.NoError(t, bot.HandleMessage(context.Background(), &Message{ID: messageID, ChatID: chatID, UserID: adminChat497,
		Text: "what is this?", FileID: fileID, FileName: name}))
	require.Eventually(t, func() bool { return len(turns.all()) == before+1 }, 10*time.Second, time.Millisecond)
	return turns.all()[before]
}

func TestUploads1749_EachMessageKeepsItsOwnFile(t *testing.T) {
	for name, project := range map[string]string{"no active project": "", "one project": "alpha"} {
		t.Run(name, func(t *testing.T) {
			bot, turns, tmp, workspace := bot1749(t)
			root := tmp
			if project != "" {
				root = filepath.Join(workspace, project, "uploads")
			}
			want := map[string]string{}
			for i, m := range []struct{ chat, id int64 }{{adminChat497, 1}, {userChat497, 1}, {groupChat497, 1}, {adminChat497, 2}} {
				bot.setActiveProject(m.chat, project)
				file := fmt.Sprintf("f%d", i)
				turn := send1749(t, bot, turns, m.chat, m.id, file, "photo.jpg")
				require.Len(t, turn.Attachments, 1)
				require.Equal(t, "photo.jpg", turn.Attachments[0].Name, "the sender's name")
				path := turn.Attachments[0].ChannelRef
				require.Equal(t, "photo.jpg", filepath.Base(path), "a task's input keeps the name")
				require.Contains(t, turn.Text, fmt.Sprintf("input_files: [%q]", path))
				require.True(t, strings.HasPrefix(path, root+string(filepath.Separator)), "%s is not under %s", path, root)
				want[path] = "picture " + file
			}
			require.Len(t, want, 4, "two messages share a path")
			for path, bytes := range want { // read after all of them came in
				got, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, bytes, string(got))
			}
		})
	}
}

// Without a project the files wait in the shared temp folder of the machine.
func TestUploads1749_TheTempFolderIsPrivateAndDoesNotGrow(t *testing.T) {
	bot, turns, _, _ := bot1749(t)
	path := send1749(t, bot, turns, userChat497, 1, "f1", "photo.jpg").Attachments[0].ChannelRef
	for _, dir := range []string{filepath.Dir(path), filepath.Dir(filepath.Dir(path))} {
		fi, err := os.Stat(dir)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o700), fi.Mode().Perm(), dir)
	}
	old := time.Now().Add(-25 * time.Hour)
	require.NoError(t, os.Chtimes(filepath.Dir(path), old, old))
	next := send1749(t, bot, turns, userChat497, 2, "f2", "photo.jpg").Attachments[0].ChannelRef
	require.NoFileExists(t, path, "a day old: its turn is over")
	require.FileExists(t, next)
}

func TestUploads1749_ANameWithAPathWritesNothing(t *testing.T) {
	bot, turns, tmp, _ := bot1749(t)
	turn := send1749(t, bot, turns, userChat497, 1, "f1", "../../escape.txt")
	require.Empty(t, turn.Attachments)
	for _, at := range []string{"", "*", "*/*", "*/*/*"} {
		found, err := filepath.Glob(filepath.Join(filepath.Dir(tmp), at, "escape.txt"))
		require.NoError(t, err)
		require.Empty(t, found)
	}
}
