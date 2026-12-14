package registry

// GitHub #965 (github-app-channel design, "Phase 2b: unattended weekly
// grooming"): the eight project keys that bound the weekly grooming job.
// Each write is bounded by the daemon, so the keys fail closed: a move may
// take off only an allowlisted label, a cap must be set before its switch
// works, and comments count as an agent write.

import (
	"strings"
	"testing"
)

func groomingBase() ProjectForgeIssues {
	return ProjectForgeIssues{
		LabelsEnabled: true, WritesWithoutApproval: true,
		AllowedLabels:        []string{"bug", "P2", "release:current", "release:next"},
		RemovableLabels:      []string{"release:current", "release:next"},
		EvidenceLabels:       []string{"release:current"},
		CommentsEnabled:      true,
		MaxCommentsPerRun:    40,
		MaxLabelWritesPerRun: 60,
		CloseBatchesEnabled:  true, MaxCloseProposalsPerRun: 20,
	}
}

func TestForgeGrooming965_ValidKeysPass(t *testing.T) {
	if err := groomingBase().Validate(); err != nil {
		t.Fatalf("the template's keys must validate: %v", err)
	}
}

func TestForgeGrooming965_ValidationFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		mut        func(*ProjectForgeIssues)
	}{
		{"a removable label outside allowed_labels", "removable_labels", func(p *ProjectForgeIssues) { p.RemovableLabels = []string{"P1"} }},
		{"an evidence label outside allowed_labels", "evidence_labels", func(p *ProjectForgeIssues) { p.EvidenceLabels = []string{"security"} }},
		{"comments on with no cap", "max_comments_per_run", func(p *ProjectForgeIssues) { p.MaxCommentsPerRun = 0 }},
		{"close batches on with no cap", "max_close_proposals_per_run", func(p *ProjectForgeIssues) { p.MaxCloseProposalsPerRun = 0 }},
		{"a negative label cap", "max_label_writes_per_run", func(p *ProjectForgeIssues) { p.MaxLabelWritesPerRun = -1 }},
		{"a comment cap past the bound", "max_comments_per_run", func(p *ProjectForgeIssues) { p.MaxCommentsPerRun = MaxGroomingCap + 1 }},
		{"moves with no label-write cap", "max_label_writes_per_run", func(p *ProjectForgeIssues) { p.MaxLabelWritesPerRun = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := groomingBase()
			tc.mut(&p)
			err := p.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want a refusal naming %q, got %v", tc.want, err)
			}
		})
	}
}

// A project with none of the new keys keeps validating as before: the keys
// are opt-in, and labels_enabled alone (phase 1/2 projects) needs no cap.
func TestForgeGrooming965_ExistingProjectsUnaffected(t *testing.T) {
	p := ProjectForgeIssues{LabelsEnabled: true, AllowedLabels: []string{"bug"}}
	if err := p.Validate(); err != nil {
		t.Fatalf("a project without the grooming keys must still validate: %v", err)
	}
}

// Comments are an agent write steered by untrusted text, so they need the
// operator's acceptance like labels do; close batches do not, because each
// close is approved on the phone.
func TestForgeGrooming965_WritesEffective(t *testing.T) {
	p := ProjectForgeIssues{CommentsEnabled: true, MaxCommentsPerRun: 5}
	if p.WritesEffective() {
		t.Fatal("comments without writes_without_approval must not be effective")
	}
	p.WritesWithoutApproval = true
	if !p.WritesEffective() {
		t.Fatal("comments with writes_without_approval are an effective write")
	}
	q := ProjectForgeIssues{CloseBatchesEnabled: true, MaxCloseProposalsPerRun: 5}
	if q.WritesEffective() {
		t.Fatal("close batches are approved per row; they are not an unapproved agent write")
	}
}

func TestForgeGrooming965_RemovableAndEvidence(t *testing.T) {
	p := groomingBase()
	if !p.LabelRemovable("release:next") || p.LabelRemovable("P2") || p.LabelRemovable("security") {
		t.Fatal("only removable_labels may be taken off by a move")
	}
	if !p.NeedsEvidence("release:current") || p.NeedsEvidence("release:next") {
		t.Fatal("only evidence_labels need a commit sha")
	}
}

// GitHub #1050: max_reads_per_run is bounded like the other per-run caps.
func TestForgeGrooming1050_MaxReadsPerRunRange(t *testing.T) {
	for n, ok := range map[int]bool{0: true, 200: true, MaxGroomingCap: true, -1: false, MaxGroomingCap + 1: false} {
		err := (ProjectForgeIssues{MaxReadsPerRun: n}).validateGrooming()
		if ok != (err == nil) {
			t.Errorf("max_reads_per_run %d: err %v", n, err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "max_reads_per_run")) {
			t.Errorf("max_reads_per_run %d: refusal must name the key, got %v", n, err)
		}
	}
}
