package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

// GitHub #961 (GDPR design §4.29): every subject verb that reads or changes a
// subject's data writes one admin_audit row naming who ran it, never content.

type captureAudit961 struct {
	persistence.AdminAuditRepository
	rows []*persistence.AdminAuditEntry
	fail bool
}

func (c *captureAudit961) Insert(_ context.Context, e *persistence.AdminAuditEntry) error {
	if c.fail {
		return errors.New("audit table unavailable")
	}
	c.rows = append(c.rows, e)
	return nil
}

func TestAuditSubjectVerbWritesNoContent961(t *testing.T) {
	a := &captureAudit961{}
	if err := auditSubjectVerb(context.Background(), a, "export", "dsr_1", map[string]any{"items": 3, "withheld": 1}); err != nil {
		t.Fatal(err)
	}
	if len(a.rows) != 1 {
		t.Fatalf("rows = %d", len(a.rows))
	}
	r := a.rows[0]
	if r.Action != "subject.export" || r.Target != "dsr_1" || r.Source != "cli" || !strings.HasPrefix(r.Principal, "cli:") {
		t.Errorf("row = %+v", r)
	}
	if r.After != `{"items":3,"withheld":1}` {
		t.Errorf("after = %s", r.After)
	}
	if err := auditSubjectVerb(context.Background(), nil, "export", "dsr_1", nil); err == nil {
		t.Error("no audit store must be refused, never skipped")
	}
}

func TestAuditSubjectChangeNamesTheManualRecord961(t *testing.T) {
	err := auditSubjectChange(context.Background(), &captureAudit961{fail: true}, "link", "ds_1", map[string]any{"rows": 2})
	if err == nil || !strings.Contains(err.Error(), "record this manually") || !strings.Contains(err.Error(), "ds_1") ||
		!strings.Contains(err.Error(), `"rows":2`) || !strings.Contains(err.Error(), "COMPLETED") {
		t.Fatalf("got %v", err)
	}
}

// Each listed verb's handler writes its action; `requests` writes none
// (it lists ids and states, no subject data).
func TestEverySubjectVerbAudits961(t *testing.T) {
	// Every subject*.go source file, so a verb in a new file is seen too
	// (review 32d6 F4).
	files, err := filepath.Glob("subject*.go")
	if err != nil {
		t.Fatal(err)
	}
	src := ""
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src += string(b)
	}
	// An identifier's value never reaches an audit call (review 32d6 F5).
	if m := regexp.MustCompile(`auditSubject(Verb|Change)\([^\n]*\.Value\b`).FindString(src); m != "" {
		t.Errorf("an audit call is passed an identifier value: %s", m)
	}
	for _, verb := range []string{"create", "identify", "link", "request", "verify", "refuse", "export",
		"provenance", "restrict", "lift-restriction", "rectify", "extend", "erase"} {
		if !regexp.MustCompile(`auditSubject(Verb|Change)\(ctx, [^"]*"` + regexp.QuoteMeta(verb) + `"`).MatchString(src) {
			t.Errorf("verb %q writes no admin_audit row", verb)
		}
	}
	if regexp.MustCompile(`auditSubject(Verb|Change)\([^)]*"requests"`).MatchString(src) {
		t.Error("`requests` lists no subject data and must not audit")
	}
}

// seedExportRequest961 is a verified access request for a subject with one
// identifier, in a fresh SQLite store.
func seedExportRequest961(t *testing.T) *subjectstore.Repository {
	t.Helper()
	db := sqlitetest.File(t, "audit961.db")
	repo := sqlite.NewDataSubjectRepository(db.DB)
	ctx := context.Background()
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: "ds_961", DisplayName: "Jane Example"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.AddIdentifier(ctx, "ds_961", datasubject.Identifier{Kind: "email", Value: "jane961@example.org",
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	req := datasubject.Request{ID: "dsr_961", SubjectID: "ds_961", Kind: datasubject.RequestAccess, State: datasubject.StateOpen, OpenedAt: now}
	if err := repo.CreateRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := req.Verify("operator", "reply from the address on file", now); err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	return repo
}

func useSubjectStores961(t *testing.T, repo *subjectstore.Repository, audit persistence.AdminAuditRepository) {
	t.Helper()
	prev := openSubjectRepo
	openSubjectRepo = func(context.Context) (*subjectstore.Repository, persistence.AdminAuditRepository, func(), error) {
		return repo, audit, func() {}, nil
	}
	t.Cleanup(func() { openSubjectRepo = prev })
}

func TestSubjectExportRefusesWithoutARecord961(t *testing.T) {
	repo := seedExportRequest961(t)
	useSubjectStores961(t, repo, &captureAudit961{fail: true})
	out := filepath.Join(t.TempDir(), "report.json")
	prevOut := subjectOutPath
	subjectOutPath = out
	t.Cleanup(func() { subjectOutPath = prevOut })
	if err := runSubjectExport(nil, []string{"dsr_961"}); err == nil || !strings.Contains(err.Error(), "export not written") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("the report was written although its record could not be")
	}
}

func TestSubjectExportRecordsBeforeWriting961(t *testing.T) {
	repo := seedExportRequest961(t)
	a := &captureAudit961{}
	useSubjectStores961(t, repo, a)
	prevOut := subjectOutPath
	subjectOutPath = filepath.Join(t.TempDir(), "report.json")
	t.Cleanup(func() { subjectOutPath = prevOut })
	if err := runSubjectExport(nil, []string{"dsr_961"}); err != nil {
		t.Fatal(err)
	}
	if len(a.rows) != 1 || a.rows[0].Action != "subject.export" || a.rows[0].Target != "dsr_961" {
		t.Fatalf("rows = %+v", a.rows)
	}
	if strings.Contains(a.rows[0].After, "jane961") || strings.Contains(a.rows[0].After, "Jane") {
		t.Fatalf("the record holds personal data: %s", a.rows[0].After)
	}
}

func TestSubjectLinkWithAFailedRecordSaysWhatToRecord961(t *testing.T) {
	repo := seedExportRequest961(t)
	useSubjectStores961(t, repo, &captureAudit961{fail: true})
	prevT, prevR := subjectLinkTable, subjectLinkRow
	subjectLinkTable, subjectLinkRow = "task_messages", "msg-961"
	t.Cleanup(func() { subjectLinkTable, subjectLinkRow = prevT, prevR })
	err := runSubjectLink(nil, []string{"ds_961"})
	if err == nil || !strings.Contains(err.Error(), "record this manually") || !strings.Contains(err.Error(), "ds_961") {
		t.Fatalf("got %v", err)
	}
}

// Review 32d6 F3: an export recorded but not written is recorded as
// undelivered, so the trail does not claim a disclosure that did not happen.
func TestSubjectExportUndeliveredIsRecorded961(t *testing.T) {
	repo := seedExportRequest961(t)
	a := &captureAudit961{}
	useSubjectStores961(t, repo, a)
	prevOut := subjectOutPath
	subjectOutPath = filepath.Join(t.TempDir(), "no-such-dir", "report.json")
	t.Cleanup(func() { subjectOutPath = prevOut })
	if err := runSubjectExport(nil, []string{"dsr_961"}); err == nil {
		t.Fatal("a write into a missing directory must fail")
	}
	if len(a.rows) != 2 || a.rows[0].Action != "subject.export" || a.rows[1].Action != "subject.export-undelivered" {
		t.Fatalf("rows = %d %+v", len(a.rows), a.rows)
	}
}
