package api

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #989 (GDPR design §4.27.2 item 2). Found at review (the design
// sweep), observable at unit: an agent's document tools read an extracted
// document linked to a restricted subject. The restriction check runs real
// SQL against SQLite.
func TestDocumentTools989_ARestrictedDocumentIsRefusedWhole(t *testing.T) {
	p, _ := fixtureProvider(t)
	db := sqlitetest.Memory(t)
	p.deps.Restrictions = db.DB
	ctx := context.Background()
	call := func(tool, args string) string {
		t.Helper()
		out, _ := p.Execute(ctx, "proj-test", qualifiedName(tool), args)
		return out
	}
	read := `{"artifact_id":"art-1","section_id":"001-intro"}`
	if got := call("document_read_section", read); !strings.Contains(got, "Hello world") {
		t.Fatalf("an unrestricted document is read: %s", got)
	}
	lift := sqlitetest.RestrictRow(t, db.DB, "extracted_documents", "extdoc_t1", "proj-test")
	for _, c := range []struct{ tool, args string }{
		{"document_read_section", read},
		{"document_get_outline", `{"artifact_id":"art-1"}`},
		{"document_get_metadata", `{"artifact_id":"art-1"}`},
	} {
		got := call(c.tool, c.args)
		if !strings.Contains(got, "restricted under Art 18") || strings.Contains(got, "Hello world") || strings.Contains(got, "Introduction") || strings.Contains(got, "Test Book") {
			t.Errorf("%s on a restricted document = %s", c.tool, got)
		}
	}
	lift()
	if got := call("document_read_section", read); !strings.Contains(got, "Hello world") {
		t.Fatalf("after the lift the document is read again: %s", got)
	}
}

// No database to check: every read is refused (review ca91 F5).
func TestDocumentTools989_NoRestrictionDatabaseRefuses(t *testing.T) {
	p, _ := fixtureProvider(t)
	p.deps.Restrictions = nil
	out, _ := p.Execute(context.Background(), "proj-test", qualifiedName("document_read_section"), `{"artifact_id":"art-1","section_id":"001-intro"}`)
	if strings.Contains(out, "Hello world") || !strings.Contains(out, "restriction check unavailable") {
		t.Fatalf("with no restriction database the read is refused: %s", out)
	}
}
