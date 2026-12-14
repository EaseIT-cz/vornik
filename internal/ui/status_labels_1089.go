package ui

import "strings"

// Statuses in plain words (GitHub #1089, proposal 4; ui-phone-first-design.md,
// "The change (2026-12-13, GitHub #1089, proposal 4)"). These two functions
// are the only place a status constant becomes words on a page; URLs, filters,
// the API and vornikctl keep the constants.

var taskStatusLabels = map[string]string{
	"PENDING":              "Pending",
	"QUEUED":               "Queued",
	"LEASED":               "Starting",
	"RUNNING":              "Running",
	"WAITING_FOR_CHILDREN": "Waiting on subtasks",
	"AWAITING_APPROVAL":    "Waiting for approval",
	"AWAITING_INPUT":       "Waiting for your answer",
	"AWAITING_EXTERNAL":    "Waiting on a reply",
	"PAUSED":               "Paused",
	"COMPLETED":            "Completed",
	"CLOSED":               "Closed",
	"FAILED":               "Failed",
	"CANCELLED":            "Cancelled",
}

var proposalStatusLabels = map[string]string{
	"DRAFT":       "Draft",
	"APPROVED":    "Approved",
	"APPLIED":     "Applied",
	"REJECTED":    "Rejected",
	"ROLLED_BACK": "Rolled back",
	"REGRESSED":   "Regressed",
}

// taskStatusLabel names a task status for a person.
func taskStatusLabel(status string) string {
	if l, ok := taskStatusLabels[status]; ok {
		return l
	}
	return sentenceCase(status)
}

// proposalStatusLabel names a control-plane proposal status for a person.
func proposalStatusLabel(status string) string {
	if l, ok := proposalStatusLabels[status]; ok {
		return l
	}
	return sentenceCase(status)
}

// sentenceCase turns an unknown constant (SOME_NEW_STATE) into "Some new
// state", so a status added later still reads as words.
func sentenceCase(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, "_", " "))
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
