package email

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1647: a dots-only Message-ID must not escape the project's
// attachment store. <..> named the parent folder, <.> the store root.
func TestSafeMessageDir1647_DotsOnlyFallsBackToUnknown(t *testing.T) {
	for _, id := range []string{"<..>", "<.>", "<...>", "..", ".", "...", "<....>"} {
		if got := safeMessageDir(id); got != "unknown" {
			t.Errorf("safeMessageDir(%q) = %q, want unknown", id, got)
		}
	}
}

func TestPersistAttachments1647_DotsOnlyStaysInsideStoreRoot(t *testing.T) {
	for _, id := range []string{"<..>", "<.>", "<...>"} {
		dir := t.TempDir()
		repo := &fakeArtifactRepo{}
		atts := []ParsedAttachment{{Filename: "a.txt", ContentType: "text/plain", Content: []byte("hi"), SizeBytes: 2}}
		persisted, err := PersistAttachments(context.Background(), persistAttachmentDeps{
			Repo: repo, StoreDir: dir, ProjectID: "proj-1", MessageID: id,
		}, atts)
		if err != nil {
			t.Fatalf("MessageID %q: PersistAttachments: %v", id, err)
		}
		if len(persisted) != 1 {
			t.Fatalf("MessageID %q: persisted = %d, want 1", id, len(persisted))
		}
		rel, err := filepath.Rel(dir, persisted[0].StoragePath)
		if err != nil || strings.HasPrefix(rel, "..") {
			t.Errorf("MessageID %q: storage path %q escapes store root %q", id, persisted[0].StoragePath, dir)
		}
		if !strings.HasPrefix(persisted[0].StoragePath, filepath.Join(dir, "unknown")+string(filepath.Separator)) {
			t.Errorf("MessageID %q: storage path %q, want under %q", id, persisted[0].StoragePath, filepath.Join(dir, "unknown"))
		}
	}
}
