package ui

// GitHub #477 (found at review: the GDPR umbrella audit 2026-10-21, #115,
// listed the free-text backstop as reaching memory chunks only). The page
// proposes chat turns, task messages and extracted documents too (design
// §4.25.2 items 4 and 5): the table of a confirm comes from the decision's
// kind, never from the form; a document is re-checked by reading that one
// document; the scan's denominator is shown.

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

// fakeTextDocs adds extracted documents to the fake search.
type fakeTextDocs struct {
	*fakeTextSearch
	docs []persistence.SubjectDocument
}

func (f fakeTextDocs) ListDocuments(_ context.Context, q persistence.SubjectDocumentQuery) ([]persistence.SubjectDocument, int, error) {
	var out []persistence.SubjectDocument
	for _, d := range f.docs {
		if q.DocumentID == "" || d.ID == q.DocumentID {
			out = append(out, d)
		}
	}
	return out, len(f.docs) + 3, nil // three more in scope than listed: "beyond the newest 200"
}

func docOnDisk(t *testing.T, id, text string) persistence.SubjectDocument {
	t.Helper()
	dir := filepath.Join(t.TempDir(), id)
	if err := os.MkdirAll(filepath.Join(dir, "sections"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sections", "intro.md"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return persistence.SubjectDocument{ID: id, ProjectID: "p1", StoragePath: dir, Outline: `[{"section_id":"intro"}]`,
		TotalTextBytes: int64(len(text)), ExtractedAt: "2026-11-30"}
}

func fixture477(t *testing.T) (*resolveFixture, *Server) {
	f := newResolveFixture()
	f.text.rows = append(f.text.rows,
		persistence.SubjectTextMention{Table: persistence.TextTableChatAuditLog, RowID: "chat_1", ProjectID: "p1", Content: "Jane Doe asked for a refund", CreatedAt: "2026-11-01"},
		persistence.SubjectTextMention{Table: persistence.TextTableTaskMessages, RowID: "msg_1", ProjectID: "p1", Content: "email Jane Doe the contract", CreatedAt: "2026-11-02"},
	)
	text := fakeTextDocs{fakeTextSearch: f.text, docs: []persistence.SubjectDocument{docOnDisk(t, "doc_1", "Contract between ACME and Jane Doe")}}
	s := NewServer(
		WithRegulatoryLedgers(f.reqs, nil, nil, f.audit),
		WithSubjectResolution(f.kg, f.links, text, f.screen),
		WithOperatorCapability(config.AdminConfig{Enabled: true, AllowedKeys: []string{"sk-operator"}}),
	)
	return f, s
}

func TestSubjectResolve477_ProposesEveryTableAndShowsTheDenominator(t *testing.T) {
	_, s := fixture477(t)
	rec := resolveDo(s, http.MethodPost, resolvePath(resolveReq), searchForm(), withAuthOff)
	body := rec.Body.String()
	for _, want := range []string{`name="chat:chat_1"`, `name="task:msg_1"`, `name="doc:doc_1"`, `name="chunk:chunk_new"`,
		"chat turn", "task message", "extracted document", "section intro",
		"Searched 1 of 4 extracted documents in scope", "3 beyond the newest 200", "another person's active restriction"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func TestSubjectResolve477_AConfirmLinksTheKindsTable(t *testing.T) {
	f, s := fixture477(t)
	form := searchForm()
	form.Set("action", "apply")
	form.Set("chat:chat_1", "confirm")
	form.Set("task:msg_1", "confirm")
	form.Set("doc:doc_1", "confirm")
	form.Set("chunk:chat_1", "confirm") // a chat row under the chunk kind: the chunk re-check finds nothing
	form.Set("users:u_1", "confirm")    // a kind outside the backstop: ignored
	form.Set("table", "users")          // a table value in the form is never read
	if rec := resolveDo(s, http.MethodPost, resolvePath(resolveReq), form, withAuthOff); rec.Code != http.StatusOK {
		t.Fatalf("apply: %d", rec.Code)
	}
	got := map[string]datasubject.LinkableTable{}
	for _, l := range f.links.added {
		got[l.RowID] = l.Table
		if l.Source != datasubject.SourceOperatorAsserted || l.Confidence != datasubject.ConfidenceProbable || l.ProjectID != "p1" {
			t.Errorf("link shape %+v", l)
		}
	}
	want := map[string]datasubject.LinkableTable{"chat_1": datasubject.TableChatAuditLog, "msg_1": datasubject.TableTaskMessages,
		"doc_1": datasubject.TableExtractedDocuments}
	if len(got) != len(want) {
		t.Fatalf("links %+v, want %+v", got, want)
	}
	for row, table := range want {
		if got[row] != table {
			t.Errorf("%s linked in %q, want %q", row, got[row], table)
		}
	}
}

func TestSubjectResolve477_ADocumentThatNoLongerMatchesIsRefused(t *testing.T) {
	f, s := fixture477(t)
	if err := os.WriteFile(filepath.Join(mustDocDir(t, s), "sections", "intro.md"), []byte("no names now"), 0o600); err != nil {
		t.Fatal(err)
	}
	form := searchForm()
	form.Set("action", "apply")
	form.Set("doc:doc_1", "confirm")
	rec := resolveDo(s, http.MethodPost, resolvePath(resolveReq), form, withAuthOff)
	if len(f.links.added) != 0 || !strings.Contains(rec.Body.String(), "no longer matches") {
		t.Errorf("a document whose text changed was linked: %+v", f.links.added)
	}
}

// mustDocDir is the fixture document's storage directory.
func mustDocDir(t *testing.T, s *Server) string {
	t.Helper()
	docs, _, err := s.resolveText.(persistence.SubjectDocumentList).ListDocuments(context.Background(), persistence.SubjectDocumentQuery{DocumentID: "doc_1"})
	if err != nil || len(docs) != 1 {
		t.Fatalf("doc: %v", err)
	}
	return docs[0].StoragePath
}

// Review 7e92 F1: when the transcript searches fill the render cap, a found
// document is not dropped silently: the page says more matches exist.
func TestSubjectResolve477_ADocumentPastTheCapShowsTheCapLine(t *testing.T) {
	f, s := fixture477(t)
	for i := 0; i < resolveTextCap+5; i++ {
		f.text.rows = append(f.text.rows, persistence.SubjectTextMention{Table: persistence.TextTableChatAuditLog,
			RowID: "chat_fill_" + string(rune('a'+i%26)) + string(rune('a'+i/26)), ProjectID: "p1", Content: "Jane Doe"})
	}
	body := resolveDo(s, http.MethodPost, resolvePath(resolveReq), searchForm(), withAuthOff).Body.String()
	if !strings.Contains(body, "More matches exist than are shown") {
		t.Error("the cap line is missing when candidates were dropped")
	}
	if strings.Count(body, "text-candidate") != resolveTextCap {
		t.Errorf("rendered %d candidates, want the cap %d", strings.Count(body, "text-candidate"), resolveTextCap)
	}
}
