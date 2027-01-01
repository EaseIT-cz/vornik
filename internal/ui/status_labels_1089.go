package ui

import "vornik.io/vornik/internal/taskstatus"

// Statuses in plain words (GitHub #1089, proposal 4; ui-phone-first-design.md,
// "The change (2026-12-13, GitHub #1089, proposal 4)"). These two functions
// are the only place a status constant becomes words on a page; URLs, filters,
// the API and vornikctl keep the constants.

var proposalStatusLabels = map[string]string{
	"DRAFT":       "Draft",
	"APPROVED":    "Approved",
	"APPLIED":     "Applied",
	"REJECTED":    "Rejected",
	"ROLLED_BACK": "Rolled back",
	"REGRESSED":   "Regressed",
}

// taskStatusLabel names a task status for a person, in the words every chat
// channel uses too (GitHub #1102).
func taskStatusLabel(status string) string { return taskstatus.Label(status) }

// proposalStatusLabel names a control-plane proposal status for a person.
func proposalStatusLabel(status string) string {
	if l, ok := proposalStatusLabels[status]; ok {
		return l
	}
	return taskstatus.SentenceCase(status)
}
