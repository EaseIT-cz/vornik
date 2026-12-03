package agentbench

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

// cutDatesFile maps each published task set's digest to its file name and the
// day it was published (GitHub #999, public agent benchmark design §6). It is
// a separate file, so the date is outside every task-set digest, and keyed by
// digest, so a copied set keeps its date and an edited one has none.
const cutDatesFile = "cut-dates.json"

//go:embed tasksets/cut-dates.json
var cutDatesJSON []byte

// CutDateEntry is one published task set: its file name, its cut date
// (YYYY-MM-DD, the committer date of the earliest commit touching the file in
// the Community repository), and that commit, so the date can be checked.
type CutDateEntry struct {
	File        string `json:"file"`
	Cut         string `json:"cut"`
	FirstCommit string `json:"firstCommit"`
}

var cutDates = sync.OnceValue(func() map[string]CutDateEntry {
	m := map[string]CutDateEntry{}
	if err := json.Unmarshal(cutDatesJSON, &m); err != nil {
		// The file is embedded at build time and checked by
		// TestCutDatesCoverEveryTaskSet999; an unreadable one is a build defect.
		panic(fmt.Sprintf("agentbench: embedded %s: %v", cutDatesFile, err))
	}
	return m
})

// CutDate returns the published task set whose digest is taskSetSHA256.
// false means the set was never published as it stands: a user's own set, or
// a published one whose tasks were edited.
func CutDate(taskSetSHA256 string) (CutDateEntry, bool) {
	e, ok := cutDates()[taskSetSHA256]
	return e, ok
}

// DigestTasks is TaskSetDigest over a loaded task set: the digest the harness
// records as the arm's TaskSetSHA256 and taskset-hash prints. A duplicate id
// is refused, since the digest would cover only one of the two tasks.
func DigestTasks(tasks []TaskSpec) (string, error) {
	ids := make([]string, 0, len(tasks))
	bodies := make(map[string]string, len(tasks))
	for _, t := range tasks {
		if _, dup := bodies[t.ID]; dup {
			return "", fmt.Errorf("task id %q appears twice: the digest would silently cover only one of them", t.ID)
		}
		body, err := TaskBody(t)
		if err != nil {
			return "", err
		}
		ids = append(ids, t.ID)
		bodies[t.ID] = body
	}
	return TaskSetDigest(ids, bodies), nil
}

// newRunManifestDates is the two dates a run's manifest records: its task
// set's cut date, by the arm's digest, and the day it started.
func newRunManifestDates(taskSetSHA256, startedOn string) RunManifest {
	m := RunManifest{StartedOn: startedOn}
	if e, ok := CutDate(taskSetSHA256); ok {
		m.TaskSetCutDate = e.Cut
	}
	return m
}

// earlierDate returns the earlier of two YYYY-MM-DD dates, ignoring an empty
// one (a journal written before GitHub #999 has none).
func earlierDate(a, b string) string {
	if a == "" || (b != "" && b < a) {
		return b
	}
	return a
}
