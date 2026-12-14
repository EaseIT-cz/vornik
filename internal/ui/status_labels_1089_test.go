package ui

// GitHub #1089, proposal 4 (ui-phone-first-design.md, "The change
// (2026-12-13, GitHub #1089, proposal 4)"): statuses in plain words, from
// one function per vocabulary. Found at: production (the #1089 audit: LEASED,
// "Waiting children", "Awaiting ext.", DAEMON and LIVE-APPLY on screen).
// Regression test at: integration (the console handlers' rendered pages,
// in status_labels_pages_1089_test.go) and unit (the label tables here).

import "testing"

func TestTaskStatusLabel_1089(t *testing.T) {
	want := map[string]string{
		"PENDING": "Pending", "QUEUED": "Queued", "LEASED": "Starting", "RUNNING": "Running",
		"WAITING_FOR_CHILDREN": "Waiting on subtasks", "AWAITING_APPROVAL": "Waiting for approval",
		"AWAITING_INPUT": "Waiting for your answer", "AWAITING_EXTERNAL": "Waiting on a reply",
		"PAUSED": "Paused", "COMPLETED": "Completed", "CLOSED": "Closed", "FAILED": "Failed",
		"CANCELLED": "Cancelled", "SOME_NEW_STATE": "Some new state", "": "",
	}
	for in, w := range want {
		if got := taskStatusLabel(in); got != w {
			t.Errorf("taskStatusLabel(%q) = %q, want %q", in, got, w)
		}
	}
}

func TestProposalLabels_1089(t *testing.T) {
	want := map[string]string{
		"DRAFT": "Draft", "APPROVED": "Approved", "APPLIED": "Applied", "REJECTED": "Rejected",
		"ROLLED_BACK": "Rolled back", "REGRESSED": "Regressed", "OTHER_THING": "Other thing",
	}
	for in, w := range want {
		if got := proposalStatusLabel(in); got != w {
			t.Errorf("proposalStatusLabel(%q) = %q, want %q", in, got, w)
		}
	}
}
