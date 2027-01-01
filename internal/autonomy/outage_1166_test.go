package autonomy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1166: the broker gateway was down for about 20 hours from
// 2026-12-17 23:45 UTC, through a whole trading session. Every tick recorded
// the broker-unreachable skip and no alert reached the operator. These tests
// run whole ticks (Manager.evaluate) against a fake broker, with the
// evaluation rows in a real SQLite database.

type sentAlert struct{ project, subject, body string }

type fakeAlerter struct {
	sent []sentAlert
	err  error
}

func (f *fakeAlerter) SendProjectOperator(_ context.Context, project, subject, body string) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, sentAlert{project, subject, body})
	return nil
}

type outageRig struct {
	t       *testing.T
	m       *Manager
	evals   persistence.AutonomyEvaluationRepository
	alerter *fakeAlerter
	down    atomic.Bool
	now     time.Time
	build   func() *Manager
}

var (
	inSession = time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC) // Friday 10:00 ET
	offHours  = time.Date(2026, 12, 18, 23, 0, 0, 0, time.UTC) // Friday 18:00 ET
)

func newOutageRig(t *testing.T, extraYAML string) *outageRig {
	t.Helper()
	r := &outageRig{t: t, alerter: &fakeAlerter{}, now: inSession}
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if r.down.Load() {
			// The shape of the outage: the broker answers, the gateway
			// behind it does not.
			_, _ = w.Write([]byte(`{"portfolio":null,"portfolio_error":"sidecar: connection refused"}`))
			return
		}
		_, _ = w.Write([]byte(`{"portfolio":{}}`))
	}))
	t.Cleanup(broker.Close)
	t.Setenv("VORNIK_BROKER_BASE_URL", broker.URL)

	r.evals = sqlite.NewAutonomyEvaluationRepository(sqlitetest.Memory(t).DB)
	reg := registryWithProject(t, "trader", "autonomy:\n  enabled: true\n  observe: true\n  mode: cron\n  goal: \"trade\"\n  duplicateWindow: \"0\"\n  maxTasksPerHour: 100\n  allowedTaskTypes: [\"trading\"]\n  preCheck: trading-rth\n"+extraYAML)
	require.NotNil(t, reg.GetProject("trader"), "the project did not load")
	r.build = func() *Manager {
		m := New(nil, reg, &mockTaskRepo{}, nil, WithEvaluationRepository(r.evals), WithOutageAlerter(r.alerter))
		m.clock = func() time.Time { return r.now }
		return m
	}
	r.m = r.build()
	return r
}

// tick runs one evaluation and returns the outcome of the row it wrote last.
func (r *outageRig) tick() string {
	r.t.Helper()
	require.NoError(r.t, r.m.evaluate(context.Background(), r.m.registry.GetProject("trader")))
	rows := r.rows()
	require.NotEmpty(r.t, rows)
	return rows[0].Outcome
}

func (r *outageRig) rows() []*persistence.AutonomyEvaluation {
	r.t.Helper()
	pid := "trader"
	rows, err := r.evals.List(context.Background(), persistence.AutonomyEvaluationFilter{ProjectID: &pid, PageSize: 1000})
	require.NoError(r.t, err)
	return rows
}

func TestOutage1166_OneAlertPerOutageAndOneOnRecovery(t *testing.T) {
	r := newOutageRig(t, "")
	r.down.Store(true)

	assert.Equal(t, persistence.AutonomyOutcomeDependencyDown, r.tick())
	assert.Empty(t, r.alerter.sent, "one down tick is not an outage yet")

	assert.Equal(t, persistence.AutonomyOutcomeDependencyDownAlerted, r.tick())
	require.Len(t, r.alerter.sent, 1)
	assert.Equal(t, "trader", r.alerter.sent[0].project)
	assert.Contains(t, r.alerter.sent[0].subject, "broker is unreachable")
	assert.Contains(t, r.alerter.sent[0].body, "2 scheduled runs in a row")

	for i := 0; i < 5; i++ {
		assert.Equal(t, persistence.AutonomyOutcomeDependencyDown, r.tick())
	}
	require.Len(t, r.alerter.sent, 1, "a longer outage is still one alert")

	r.down.Store(false)
	assert.Equal(t, persistence.AutonomyOutcomeWouldStart, r.tick(), "the recovering tick does its work")
	require.Len(t, r.alerter.sent, 2)
	assert.Contains(t, r.alerter.sent[1].subject, "can run again")
	r.tick()
	require.Len(t, r.alerter.sent, 2, "recovery is told once")

	// The next outage is a new one.
	r.down.Store(true)
	r.tick()
	r.tick()
	require.Len(t, r.alerter.sent, 3)
}

// Off-hours the pre-check refuses the tick before it probes the broker, so
// the broker's state there is unknown: no count, no alert, no recovery.
func TestOutage1166_OffHoursTicksNeverCount(t *testing.T) {
	r := newOutageRig(t, "")
	r.down.Store(true)
	r.now = offHours
	for i := 0; i < 4; i++ {
		assert.Equal(t, persistence.AutonomyOutcomePreCheckSkipped, r.tick())
	}
	assert.Empty(t, r.alerter.sent)

	// The night between two sessions neither counts nor resets the run.
	r.now = inSession
	r.tick()
	r.now = offHours
	r.tick()
	r.now = inSession
	assert.Equal(t, persistence.AutonomyOutcomeDependencyDownAlerted, r.tick())
	require.Len(t, r.alerter.sent, 1)

	r.down.Store(false)
	r.now = offHours
	r.tick()
	require.Len(t, r.alerter.sent, 1, "an off-hours tick cannot tell that the broker is back")
}

func TestOutage1166_APassingTickEndsTheRun(t *testing.T) {
	r := newOutageRig(t, "")
	for i := 0; i < 3; i++ {
		r.down.Store(true)
		require.Equal(t, persistence.AutonomyOutcomeDependencyDown, r.tick())
		r.down.Store(false)
		require.Equal(t, persistence.AutonomyOutcomeWouldStart, r.tick())
	}
	assert.Empty(t, r.alerter.sent, "separate single misses are not an outage, and nothing recovered")
}

// A restart builds a new Manager over the same rows.
func TestOutage1166_RestartNeitherRepeatsNorLosesTheOutage(t *testing.T) {
	r := newOutageRig(t, "")
	r.down.Store(true)
	r.tick()
	r.m = r.build()
	r.tick()
	require.Len(t, r.alerter.sent, 1, "a restart between two down ticks keeps the count")

	for i := 0; i < 3; i++ {
		r.m = r.build()
		r.tick()
	}
	require.Len(t, r.alerter.sent, 1, "restarts during the outage do not repeat the alert")

	r.m = r.build()
	r.down.Store(false)
	r.tick()
	require.Len(t, r.alerter.sent, 2, "recovery after a restart is still told")
}

// An alert that did not go out is not recorded as sent, so it is tried again.
func TestOutage1166_FailedSendIsRetried(t *testing.T) {
	r := newOutageRig(t, "")
	r.down.Store(true)
	r.alerter.err = errors.New("channel down")
	r.tick()
	assert.Equal(t, persistence.AutonomyOutcomeDependencyDown, r.tick())
	r.alerter.err = nil
	assert.Equal(t, persistence.AutonomyOutcomeDependencyDownAlerted, r.tick())
	require.Len(t, r.alerter.sent, 1)
	assert.Contains(t, r.alerter.sent[0].body, "3 scheduled runs in a row")

	r.down.Store(false)
	r.alerter.err = errors.New("channel down")
	r.tick()
	r.alerter.err = nil
	r.tick()
	require.Len(t, r.alerter.sent, 2, "the recovery message is retried too")
}

func TestOutage1166_ThresholdIsConfigurable(t *testing.T) {
	r := newOutageRig(t, "  preCheckAlertAfter: 3\n")
	r.down.Store(true)
	r.tick()
	r.tick()
	assert.Empty(t, r.alerter.sent)
	r.tick()
	require.Len(t, r.alerter.sent, 1)
}

// Without an operator channel the outage is still visible under its own
// outcome, and the tick goes on as before.
func TestOutage1166_NoChannelStillRecordsTheOutage(t *testing.T) {
	r := newOutageRig(t, "")
	r.m.outageAlerter = nil
	assert.False(t, r.m.OutageAlertsWired())
	r.down.Store(true)
	r.tick()
	assert.Equal(t, persistence.AutonomyOutcomeDependencyDown, r.tick())
	assert.True(t, strings.Contains(r.rows()[0].Reason, "broker MCP not reachable"))
	r.down.Store(false)
	assert.Equal(t, persistence.AutonomyOutcomeWouldStart, r.tick())
}
