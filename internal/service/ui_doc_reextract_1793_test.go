package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/extractor"
	"vornik.io/vornik/internal/extractor/epub"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/ui"
)

// GitHub #1793: the "Re-extract" button deleted the document's record before it
// looked at the original file. With the file gone (retention), broken or of a
// type nothing reads, the document left the library and its text folder stayed
// on the disk without a record that names it. These tests press the button
// through the page handler, on a real database and real folders.
func TestReExtractButton_KeepsTheDocument_1793(t *testing.T) {
	const epubMime = "application/epub+zip"
	cases := []struct {
		name       string
		artifact   bool   // the original file's record exists
		mime       string // of the original file
		body       []byte // nil: the file itself is gone
		wantNotice string // part of the message on the page
		wantNew    bool   // the text was extracted again
	}{
		{name: "original removed by retention", wantNotice: "original file is no longer stored"},
		{name: "record without its file", artifact: true, mime: epubMime, wantNotice: "re-extract"},
		{name: "extractor fails", artifact: true, mime: epubMime, body: []byte("not a book"), wantNotice: "re-extract"},
		{name: "no extractor for the type", artifact: true, mime: "application/x-unknown", body: []byte("x"), wantNotice: "no extractor"},
		{name: "good file", artifact: true, mime: epubMime, body: fixtureEPUBBytes(t), wantNotice: "re-extracted", wantNew: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := newConflictTestDB(t)
			docs := sqlite.NewExtractedDocumentRepository(db.DB)
			arts := sqlite.NewArtifactRepository(db.DB)
			base := t.TempDir()

			oldDir := filepath.Join(base, "proj", "extracted", "extdoc_old")
			if err := os.MkdirAll(oldDir, 0o700); err != nil {
				t.Fatal(err)
			}
			ext := epub.New()
			before := &persistence.ExtractedDocument{ID: "extdoc_old", ProjectID: "proj", SourceArtifactID: "art-1",
				ExtractorName: ext.Name(), ExtractorVersion: ext.Version(), MimeType: epubMime,
				StoragePath: oldDir, SectionCount: 7, Status: persistence.ExtractedDocumentStatusOK}
			if err := docs.Upsert(ctx, before); err != nil {
				t.Fatal(err)
			}
			opener := stubArtifactOpener{byID: map[string][]byte{}}
			if tc.artifact {
				mime := tc.mime
				if err := arts.Create(ctx, &persistence.Artifact{ID: "art-1", ProjectID: "proj", Name: "book.bin",
					ArtifactClass: persistence.ArtifactClassInput, StoragePath: filepath.Join(base, "gone.bin"), MimeType: &mime}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.body != nil {
				opener.byID["art-1"] = tc.body
			}
			reg := extractor.NewRegistry()
			if err := reg.Register(ext, epubMime); err != nil {
				t.Fatal(err)
			}
			srv := ui.NewServer(
				ui.WithExtractedDocumentsRepository(docs),
				ui.WithDocumentReExtractor(newUIDocumentReExtractor(reg, &extractor.Runner{Repo: docs, BasePath: base},
					docs, arts, nil, opener, zerolog.Nop())),
			)

			rec := httptest.NewRecorder()
			srv.ProjectDocumentReExtract(rec, httptest.NewRequest(http.MethodPost, "/ui/projects/proj/documents/extdoc_old/re-extract", nil), "proj", "extdoc_old")

			if rec.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303", rec.Code)
			}
			after, err := docs.Get(ctx, "extdoc_old")
			if err != nil {
				t.Fatalf("the document left the library: %v", err)
			}
			if _, err := os.Stat(after.StoragePath); err != nil {
				t.Errorf("the record names a folder that is not there: %v", err)
			}
			if got := after.StoragePath != oldDir; got != tc.wantNew {
				t.Errorf("extracted again = %v, want %v", got, tc.wantNew)
			}
			if tc.wantNew {
				if after.SectionCount != 1 {
					t.Errorf("sections = %d, want the 1 of the new extraction", after.SectionCount)
				}
				if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
					t.Errorf("the replaced folder stays without a record: %v", err)
				}
			}
			loc, _ := url.QueryUnescape(rec.Header().Get("Location"))
			seen := loc + " " + strings.Join(rec.Header().Values("Set-Cookie"), " ")
			if !strings.Contains(seen, tc.wantNotice) {
				t.Errorf("notice %q does not say %q", seen, tc.wantNotice)
			}
		})
	}
}

// A file of another project is refused, and nothing of either project changes.
func TestReExtract_ForeignFileIsRefused_1793(t *testing.T) {
	ctx := context.Background()
	db := newConflictTestDB(t)
	docs := sqlite.NewExtractedDocumentRepository(db.DB)
	arts := sqlite.NewArtifactRepository(db.DB)
	if err := arts.Create(ctx, &persistence.Artifact{ID: "art-1", ProjectID: "other", Name: "a.epub",
		ArtifactClass: persistence.ArtifactClassInput, StoragePath: "/none"}); err != nil {
		t.Fatal(err)
	}
	if err := docs.Upsert(ctx, &persistence.ExtractedDocument{ID: "d", ProjectID: "proj", SourceArtifactID: "art-1",
		ExtractorName: "e", ExtractorVersion: "1", StoragePath: "/none"}); err != nil {
		t.Fatal(err)
	}
	re := newUIDocumentReExtractor(extractor.NewRegistry(), &extractor.Runner{Repo: docs, BasePath: t.TempDir()},
		docs, arts, nil, stubArtifactOpener{}, zerolog.Nop())
	if err := re.ReExtract(ctx, "proj", "art-1"); err == nil {
		t.Error("a file of another project was read")
	}
	if _, err := docs.Get(ctx, "d"); err != nil {
		t.Errorf("the record is gone: %v", err)
	}
}
