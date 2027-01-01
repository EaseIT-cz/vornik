package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1494: copies of a Telegram chat made with /save are files. The erasure
// handled them; the report a person receives and the erasure's preview were silent.
func TestSubjectReport1494_NamesTelegramSaves(t *testing.T) {
	db := sqlitetest.File(t, "saves-1494.db")
	repo := sqlite.NewDataSubjectRepository(db.DB)
	ctx := context.Background()
	root := t.TempDir()
	for _, f := range []string{"42/trip.json", "42/plans.json", "43/secret.json"} {
		if err := os.MkdirAll(filepath.Join(root, "saves", filepath.Dir(f)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "saves", f), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: "ds", DisplayName: "Jane Example"}); err != nil {
		t.Fatal(err)
	}
	for _, chat := range []string{"telegram/42", "telegram/44"} {
		if err := repo.AddLink(ctx, "ds", datasubject.Link{Table: datasubject.TableChannelSessions, RowID: chat, Source: datasubject.SourceOperatorAsserted,
			Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.ExclusiveRow}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	req := datasubject.Request{ID: "dsr", SubjectID: "ds", Kind: datasubject.RequestAccess, State: datasubject.StateOpen, OpenedAt: now}
	if err := repo.CreateRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := req.Verify("operator", "authenticated session", now); err != nil {
		t.Fatal(err)
	}
	report := func(sessionPath string) string {
		cfg := &config.Config{}
		cfg.Telegram.SessionPath = sessionPath
		exp, _, _, _, err := assembleSubjectExport(ctx, repo, req, cfg)
		if err != nil {
			t.Fatal(err)
		}
		plan := &datasubject.ErasurePlan{Actions: []datasubject.Action{{Table: datasubject.TableChannelSessions, RowID: "telegram/42"},
			{Table: datasubject.TableChannelSessions, RowID: "telegram/44"}, {Table: datasubject.TableTasks, RowID: "42"}}}
		noteTelegramSaves(plan, cfg)
		preview, inReport := strings.Join(plan.Limitations, "\n"), strings.Join(exp.Limitations, "\n")
		if !strings.Contains(inReport, preview) {
			t.Errorf("the preview says %q, the report %q", preview, inReport)
		}
		return preview
	}
	if got := report(filepath.Join(root, "sessions.json")); strings.Count(got, "\n") != 0 || !strings.Contains(got, "The Telegram chat 42 has 2 copies") {
		t.Errorf("notes: %q", got)
	}
	if got := report("/nonexistent/vornik-test/sessions.json"); strings.Count(got, "could not be read") != 2 {
		t.Errorf("notes without the folder: %q", got)
	}
	if got := report(""); got != "" {
		t.Errorf("notes without a session file: %q", got)
	}
}
