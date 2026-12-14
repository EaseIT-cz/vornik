package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// The verification_sources doctor check (GitHub #1062, slice 1 of the
// verified-outcome learning design): a measurement, so OK whenever it runs.

type stubVerificationRepo struct {
	rows  []persistence.TaskVerdict
	err   error
	since time.Time
}

func (s *stubVerificationRepo) ListTaskVerdicts(_ context.Context, since time.Time) ([]persistence.TaskVerdict, error) {
	s.since = since
	return s.rows, s.err
}

func TestVerificationSources_SkippedWhenNotWired_1062(t *testing.T) {
	h := &DoctorHandlers{}
	c := h.checkVerificationSources(context.Background())
	if c.Name != "verification_sources" || c.Status != "SKIPPED" {
		t.Fatalf("got %+v", c)
	}
}

func TestVerificationSources_ReadsFourteenDaysAndStatesTheDenominator_1062(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	var rows []persistence.TaskVerdict
	for i := 0; i < 261; i++ { // the bench's saturated tester verdict
		rows = append(rows, persistence.TaskVerdict{TaskID: fmt.Sprintf("t%d", i), ProjectID: "agentbench", WorkflowID: "dev-pipeline",
			Source: persistence.TaskVerdictSourceTester, Verdict: persistence.TaskVerdictPass, RecordedAt: now.Add(-time.Duration(i) * time.Minute)})
	}
	for i := 0; i < 40; i++ { // an informative judge, 15 fails
		v := persistence.TaskVerdictPass
		if i < 15 {
			v = persistence.TaskVerdictFail
		}
		rows = append(rows, persistence.TaskVerdict{TaskID: fmt.Sprintf("j%d", i), ProjectID: "assistant", WorkflowID: "research",
			Source: persistence.TaskVerdictSourceJudge, Verdict: v, RecordedAt: now.Add(-time.Duration(i) * time.Minute)})
	}
	rows = append(rows, persistence.TaskVerdict{TaskID: "odd", ProjectID: "assistant", WorkflowID: "research",
		Source: persistence.TaskVerdictSourceJudge, Verdict: "unmapped:maybe", RecordedAt: now})
	repo := &stubVerificationRepo{rows: rows}
	h := &DoctorHandlers{}
	h.SetVerificationEvidenceRepository(repo)
	h.verificationNow = func() time.Time { return now }

	c := h.checkVerificationSources(context.Background())
	if c.Status != "OK" {
		t.Fatalf("a measurement is OK whenever it runs, got %+v", c)
	}
	if !repo.since.Equal(now.Add(-14 * 24 * time.Hour)) {
		t.Fatalf("reads 14 days, since = %v", repo.since)
	}
	for _, want := range []string{"302 verdicts", "14 days", "2 (project, workflow, source)", "1 informative", "1 saturated", "1 skipped"} {
		if !strings.Contains(c.Message, want) {
			t.Fatalf("message %q lacks %q", c.Message, want)
		}
	}
	wantItems := []string{
		"agentbench/dev-pipeline tester saturated pass=50 fail=0 abstain=0",
		"assistant/research judge informative pass=25 fail=15 abstain=0 skipped=1",
	}
	if strings.Join(c.Items, "\n") != strings.Join(wantItems, "\n") {
		t.Fatalf("items = %q, want %q", c.Items, wantItems)
	}
}

func TestVerificationSources_ARepositoryErrorIsAWarning_1062(t *testing.T) {
	h := &DoctorHandlers{}
	h.SetVerificationEvidenceRepository(&stubVerificationRepo{err: errors.New("boom")})
	c := h.checkVerificationSources(context.Background())
	if c.Status != "WARNING" || !strings.Contains(c.Message, "boom") {
		t.Fatalf("got %+v", c)
	}
}
