package persistence

import (
	"strings"
	"time"
)

// MissionStateKind is what a mission does at a moment.
type MissionStateKind string

// The kinds of MissionState.
const (
	MissionStateStopped  MissionStateKind = "stopped"
	MissionStatePaused   MissionStateKind = "paused"
	MissionStateAsks     MissionStateKind = "asks"
	MissionStateFailing  MissionStateKind = "failing"  // its last turn failed and none has succeeded since
	MissionStateThinks   MissionStateKind = "thinks"   // a turn runs
	MissionStateLimit    MissionStateKind = "limit"    // asleep at the daily limit or the cost cap
	MissionStateSleeps   MissionStateKind = "sleeps"   // nothing to do before Until, unless a job ends
	MissionStateStandsBy MissionStateKind = "standsby" // a turn is due, or a job's end will wake it
)

// The first words of the notice of a failed turn, which tell the kinds apart.
const (
	MissionModelSilent = "Its model does not answer."
	MissionStepFailed  = "Its last step failed."
)

// MissionState is the one reading of a mission's row that the console, the
// chats and the command line show (GitHub #1421: a mission whose turns failed
// stood on the first page as working; design 10.33).
type MissionState struct {
	Kind MissionStateKind
	// Until is when a failing or sleeping mission wakes by itself; nil for a
	// failing one that is trying again.
	Until *time.Time
	// Failing is the whole text about a failing mission, without the error,
	// which can hold an address: "Its model does not answer. It tries again at …".
	Failing string
}

// State reads the mission's row. Open jobs are not in it: whoever knows them
// says so beside it.
func (m *Mission) State(now time.Time) MissionState {
	ahead := func(t *time.Time) bool { return t != nil && t.After(now) }
	switch {
	case m.Status == MissionStopped:
		return MissionState{Kind: MissionStateStopped}
	case m.Status == MissionPaused:
		return MissionState{Kind: MissionStatePaused}
	case m.Status == MissionWaitingOperator:
		return MissionState{Kind: MissionStateAsks}
	case m.FailedTurns > 0:
		silent := strings.HasPrefix(m.Notice, MissionModelSilent)
		switch {
		case ahead(m.NotBefore) && !ahead(m.LeaseExpiresAt) && silent:
			return MissionState{Kind: MissionStateFailing, Until: m.NotBefore, Failing: MissionModelSilent + " It tries again at " + MissionClock(*m.NotBefore) + "."}
		case ahead(m.NotBefore) && !ahead(m.LeaseExpiresAt):
			return MissionState{Kind: MissionStateFailing, Until: m.NotBefore, Failing: MissionStepFailed + " It tries again at " + MissionClock(*m.NotBefore) + "."}
		case silent:
			return MissionState{Kind: MissionStateFailing, Failing: "Its model did not answer. It tries again now."}
		}
		return MissionState{Kind: MissionStateFailing, Failing: MissionStepFailed + " It tries again now."}
	case ahead(m.LeaseExpiresAt):
		return MissionState{Kind: MissionStateThinks}
	case ahead(m.NotBefore):
		return MissionState{Kind: MissionStateLimit, Until: m.NotBefore}
	case ahead(m.NextWakeAt):
		return MissionState{Kind: MissionStateSleeps, Until: m.NextWakeAt}
	}
	return MissionState{Kind: MissionStateStandsBy}
}

// MissionClock is a time as every text about a mission shows it.
func MissionClock(at time.Time) string { return at.UTC().Format("2 Jan 15:04") + " UTC" }
