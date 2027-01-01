package telegram

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/artifacts/s3"
	"vornik.io/vornik/internal/artifacts/s3/s3test"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// GitHub #1424 (found at review, 2026-12-25): a finished task's files were
// opened on the disk, so with S3 storage no chat received one and only the log
// said so.
func TestSendArtifactsToWatchers1424_FromS3AndNamesWhatIsMissing(t *testing.T) {
	base, server := t.TempDir(), s3test.NewClient()
	server.Objects["p/e/report.md"] = []byte("from S3")
	store, err := artifacts.New(artifacts.WithBasePath(base),
		artifacts.WithBackend(s3.NewWithClient(s3.Options{Region: "r", Bucket: "b"}, server)))
	if err != nil {
		t.Fatal(err)
	}
	row := func(name string) *persistence.Artifact {
		return &persistence.Artifact{ID: name, ProjectID: "p", Name: name, ArtifactClass: persistence.ArtifactClassOutput,
			StoragePath: base + "/p/e/" + name}
	}
	repo := &mocks.MockArtifactRepository{ListFunc: func(context.Context, persistence.ArtifactFilter) ([]*persistence.Artifact, error) {
		return []*persistence.Artifact{row("report.md"), row("gone.md")}, nil
	}}
	var mu sync.Mutex
	bodies := map[string]string{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies[r.URL.Path] += string(raw)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer api.Close()
	b, err := NewBot(BotConfig{Token: "tok", AllowUnlistedUsers: true}, chat.NewClient("https://example.com", "k", "m"),
		WithArtifactRepository(repo), WithArtifactStore(store), WithHTTPClient(api.Client()), WithAIDisclosure(alreadyDisclosed()))
	if err != nil {
		t.Fatal(err)
	}
	b.baseURL = api.URL

	b.sendArtifactsToWatchers(context.Background(), "task-1", []int64{100})

	if doc := bodies["/sendDocument"]; !strings.Contains(doc, "from S3") || !strings.Contains(doc, `filename="report.md"`) {
		t.Errorf("the file was not sent: %q", doc)
	}
	if note := bodies["/sendMessage"]; !strings.Contains(note, "could not be sent here") || !strings.Contains(note, "gone") {
		t.Errorf("the missing file was not named: %q", note)
	}
}
