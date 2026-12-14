package api

import (
	"context"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/verification"
)

// verificationWindow is how far back the verification_sources check reads.
const verificationWindow = 14 * 24 * time.Hour

// SetVerificationEvidenceRepository wires the verification_sources check
// (GitHub #1062). Nil leaves it SKIPPED.
func (h *DoctorHandlers) SetVerificationEvidenceRepository(repo persistence.VerificationEvidenceRepository) {
	if h == nil {
		return
	}
	h.verificationRepo = repo
}

// checkVerificationSources reports, per (project, workflow, source), whether
// each stored verdict about a task's result tells good results from bad ones
// (2026-12-11-verified-outcome-learning-design.md, slice 1). It measures and
// judges nothing about the install, so it is OK whenever it runs.
func (h *DoctorHandlers) checkVerificationSources(ctx context.Context) DoctorCheck {
	const name = "verification_sources"
	if h.verificationRepo == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "verification evidence repository not wired"}
	}
	now := time.Now()
	if h.verificationNow != nil {
		now = h.verificationNow()
	}
	verdicts, err := h.verificationRepo.ListTaskVerdicts(ctx, now.Add(-verificationWindow))
	if err != nil {
		return DoctorCheck{Name: name, Status: "WARNING", Message: "could not read stored verdicts: " + err.Error()}
	}
	rows := verification.Classify(verdicts)
	states := map[string]int{}
	skipped := 0
	items := make([]string, 0, len(rows))
	for _, r := range rows {
		states[r.State]++
		skipped += r.Skipped
		items = append(items, r.Item())
	}
	msg := fmt.Sprintf("examined %d verdicts over %d days; %d (project, workflow, source) rows: %d informative, %d saturated, %d insufficient, %d disagree; %d skipped (unmapped value)",
		len(verdicts), int(verificationWindow.Hours()/24), len(rows),
		states[verification.StateInformative], states[verification.StateSaturated],
		states[verification.StateInsufficient], states[verification.StateDisagrees], skipped)
	return DoctorCheck{Name: name, Status: "OK", Message: msg, Items: items}
}
