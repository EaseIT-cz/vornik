package taintlineage

import (
	"encoding/json"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/persistence"
)

// MissionSource is a taint in the form a mission stores it (GitHub #1230,
// missions design 10.16).
func MissionSource(st StepTaint) persistence.MissionSource {
	blob, err := json.Marshal(NewSourcesBlob(st))
	if err != nil { // plain strings and numbers: it cannot
		blob = nil // reads back as ungradable, which no gate lets pass
	}
	return missionSource(persistence.TaintedStepRow{RequiresReview: st.RequiresReview, UntrustedSources: blob})
}

// MissionSourceFromRow is what a task's tainted step, or a source that task
// inherited, brings to the mission that reads the task's words; false when it
// brings nothing. The record goes over as it is, without the local tools that
// had no grade when the task ran (GitHub #1298).
func MissionSourceFromRow(row persistence.TaintedStepRow) (persistence.MissionSource, bool) {
	row, counts := withoutLocalTools(row)
	return missionSource(row), counts
}

// missionSource: the hash covers all a gate decides by, so a row that weighs
// more never disappears behind one that weighs less.
func missionSource(row persistence.TaintedStepRow) persistence.MissionSource {
	st := StepTaintFromBlob(row.UntrustedSources, row.RequiresReview)
	return persistence.MissionSource{RequiresReview: row.RequiresReview, Sources: row.UntrustedSources,
		Hash: fmt.Sprintf("%s/%s/%t/%t", st.FullHash, st.MaxSeverity, st.RequiresReview, st.Ungradable)}
}

// withoutLocalTools drops the unknown sources of tools that are graded None
// today. A row that is not wholly readable, or weighs more than its unknown
// sources, stays as it is. False: nothing is left.
func withoutLocalTools(row persistence.TaintedStepRow) (persistence.TaintedStepRow, bool) {
	sources, _, dropped, recordedMax := decodeSourcesBlob(row.UntrustedSources)
	st := StepTaintFromBlob(row.UntrustedSources, row.RequiresReview)
	if row.RequiresReview || st.Ungradable || dropped > 0 || (recordedMax != SeverityNone && recordedMax != SeverityUnknown) {
		return row, true
	}
	left, maxLeft := []Source{}, SeverityNone
	for _, s := range sources {
		if _, local := firstPartyBuiltins[strings.ToLower(s.Tool)]; local && s.Severity == SeverityUnknown {
			continue
		}
		left, maxLeft = append(left, s), max(maxLeft, s.Severity)
	}
	if len(left) == len(sources) {
		return row, true
	}
	if len(left) == 0 {
		return row, false
	}
	blob, err := json.Marshal(SourcesBlob{FullHash: HashSources(left), MaxSeverity: maxLeft, Sources: left})
	if err != nil { // plain strings and numbers: it cannot
		return row, true
	}
	row.UntrustedSources = blob
	return row, true
}
