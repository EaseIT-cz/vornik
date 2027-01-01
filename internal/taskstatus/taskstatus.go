// Package taskstatus is the one place a task status constant becomes words
// for a person: the console's pages and every chat channel call Label
// (ui-phone-first-design.md, "The change (2026-12-23, GitHub #1102)"). URLs,
// filters, the API and vornikctl keep the constants.
//
// The package imports nothing of the daemon's, so any surface can reach it.
package taskstatus

import (
	"fmt"
	"strings"
)

var labels = map[string]string{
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

// Label names a task status for a person. A status added later still reads
// as words.
func Label[S ~string](status S) string {
	if l, ok := labels[string(status)]; ok {
		return l
	}
	return SentenceCase(string(status))
}

// ForModel is the status in text a chat model reads and retells: the words
// first, so the reply uses them, then the constant, which the model's own
// tools filter by. A status whose words are the constant's stays as it is.
func ForModel[S ~string](status S) string {
	l := Label(status)
	if l == SentenceCase(string(status)) {
		return string(status)
	}
	return l + " (" + string(status) + ")"
}

// EndedNote formats Label into format for a task that has ended, and is ""
// for any other status. A notice about an unsuccessful end is composed from
// the executor's in-memory task, whose status can still be LEASED or RUNNING
// (2026-05-21 incident, telegram/bot.go triggerFollowup); "did not finish
// (Starting)" would be wrong, so the notice then names no status.
func EndedNote[S ~string](format string, status S) string {
	switch string(status) {
	case "COMPLETED", "CLOSED", "FAILED", "CANCELLED":
		return fmt.Sprintf(format, Label(status))
	}
	return ""
}

// SentenceCase turns a constant (SOME_NEW_STATE) into "Some new state".
func SentenceCase(s string) string {
	s = strings.ToLower(strings.ReplaceAll(s, "_", " "))
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
