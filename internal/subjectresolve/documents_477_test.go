package subjectresolve

// GitHub #477 (found at review: the GDPR umbrella audit 2026-10-21, #115,
// listed the free-text backstop as reaching memory chunks only). The
// extracted-document scan (design §4.25.2 item 3): bounded, honest about
// what it did not read, and safe against a traversing section id or a
// symlink out of the storage directory (review 5258 N5).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

type fakeDocs struct {
	docs    []persistence.SubjectDocument
	inScope int
}

func (f fakeDocs) ListDocuments(_ context.Context, q persistence.SubjectDocumentQuery) ([]persistence.SubjectDocument, int, error) {
	var out []persistence.SubjectDocument
	for _, d := range f.docs {
		if q.DocumentID == "" || d.ID == q.DocumentID {
			out = append(out, d)
		}
	}
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, f.inScope, nil
}

// stored writes a document's sections and returns its row.
func stored(t *testing.T, id string, sections map[string]string, outline string) persistence.SubjectDocument {
	t.Helper()
	dir := filepath.Join(t.TempDir(), id)
	if err := os.MkdirAll(filepath.Join(dir, "sections"), 0o755); err != nil {
		t.Fatal(err)
	}
	var total int64
	for sid, text := range sections {
		if err := os.WriteFile(filepath.Join(dir, "sections", sid+".md"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		total += int64(len(text))
	}
	return persistence.SubjectDocument{ID: id, ProjectID: "p", StoragePath: dir, Outline: outline, TotalTextBytes: total}
}

func TestScanDocuments477_FindsAMentionAndCountsWhatItDidNotRead(t *testing.T) {
	hit := stored(t, "hit", map[string]string{"a": "intro", "b": "Invoice for Ygritte Snow"}, `[{"section_id":"a"},{"section_id":"b"}]`)
	miss := stored(t, "miss", map[string]string{"a": "nothing here"}, `[{"section_id":"a"}]`)
	big := stored(t, "big", map[string]string{"a": "x"}, `[{"section_id":"a"}]`)
	big.TotalTextBytes = ScanMaxDocumentBytes + 1
	bad := stored(t, "bad", nil, `not json`)
	got, err := ScanDocuments(context.Background(), fakeDocs{docs: []persistence.SubjectDocument{hit, miss, big, bad}, inScope: 250},
		DocumentScanQuery{SubjectID: "ds", Terms: []string{"YGRITTE"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Mentions) != 1 || got.Mentions[0].DocumentID != "hit" || got.Mentions[0].SectionID != "b" ||
		!strings.Contains(got.Mentions[0].Text, "Ygritte") {
		t.Errorf("mentions %+v", got.Mentions)
	}
	if got.InScope != 250 || got.Searched != 2 || got.Oversize != 1 || got.Unreadable != 1 || got.BeyondNewest != 246 {
		t.Errorf("denominator %+v", got)
	}
}

func TestScanDocuments477_RefusesATraversingIDAndASymlinkOut(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(outside, []byte("Ygritte's password"), 0o600); err != nil {
		t.Fatal(err)
	}
	trav := stored(t, "trav", nil, `[{"section_id":"../../secret"}]`)
	link := stored(t, "link", nil, `[{"section_id":"s"}]`)
	if err := os.Symlink(outside, filepath.Join(link.StoragePath, "sections", "s.md")); err != nil {
		t.Fatal(err)
	}
	got, err := ScanDocuments(context.Background(), fakeDocs{docs: []persistence.SubjectDocument{trav, link}, inScope: 2},
		DocumentScanQuery{Terms: []string{"ygritte"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Mentions) != 0 || got.Unreadable != 2 {
		t.Errorf("read outside the storage directory: %+v", got)
	}
}

// A section larger than the row says is charged by its real size.
func TestScanDocuments477_ChargesARealSizeNotTheStoredOne(t *testing.T) {
	d := stored(t, "liar", map[string]string{"a": strings.Repeat("x", ScanMaxDocumentBytes+10)}, `[{"section_id":"a"}]`)
	d.TotalTextBytes = 10
	got, err := ScanDocuments(context.Background(), fakeDocs{docs: []persistence.SubjectDocument{d}, inScope: 1}, DocumentScanQuery{Terms: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Oversize != 1 || got.Searched != 0 || len(got.Mentions) != 0 {
		t.Errorf("an understated document was read whole: %+v", got)
	}
}

func TestScanDocuments477_TheSearchBudgetStopsReading(t *testing.T) {
	var docs []persistence.SubjectDocument
	for i := 0; i < 20; i++ {
		docs = append(docs, stored(t, "d"+string(rune('a'+i)), map[string]string{"a": strings.Repeat("y", 2<<20-100)}, `[{"section_id":"a"}]`))
	}
	got, err := ScanDocuments(context.Background(), fakeDocs{docs: docs, inScope: 20}, DocumentScanQuery{Terms: []string{"zzz"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Searched != 16 || got.OverBudget != 4 {
		t.Errorf("the 32 MiB budget: %+v", got)
	}
}

// A confirm's re-check reads its one document outside the scan's newest-200
// and 32 MiB bounds (review 5258 N2).
func TestScanDocuments477_TheRecheckReadsOneDocument(t *testing.T) {
	d := stored(t, "old", map[string]string{"a": "Ygritte"}, `[{"section_id":"a"}]`)
	got, err := ScanDocuments(context.Background(), fakeDocs{docs: []persistence.SubjectDocument{d}, inScope: 1},
		DocumentScanQuery{DocumentID: "old", Terms: []string{"ygritte"}})
	if err != nil || len(got.Mentions) != 1 {
		t.Errorf("re-check: %+v %v", got, err)
	}
}
