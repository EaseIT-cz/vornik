package autonomy

import (
	"context"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// Outage alerts (GitHub #1166; design 11, amendment 2026-12-23). On
// 2026-12-18 the broker gateway was down for a whole trading session. Every
// tick recorded the skip and nobody was told.
//
// The evaluation rows are the only state, so a restart neither repeats an
// alert nor loses an outage. The newest DEPENDENCY_DOWN_ALERTED or
// DEPENDENCY_RECOVERED row says what the operator was last told.

// OutageAlerter tells a project's operators about an outage and reports
// whether anyone was told. *steering.OperatorAlertNotifier implements it.
type OutageAlerter interface {
	SendProjectOperator(ctx context.Context, projectID, subject, body string) error
}

// WithOutageAlerter wires the operator channel for outage alerts. Without it
// outages are recorded and nobody is told.
func WithOutageAlerter(a OutageAlerter) Option {
	return func(m *Manager) { m.outageAlerter = a }
}

// OutageAlertsWired reports whether an outage would be sent to an operator.
func (m *Manager) OutageAlertsWired() bool { return m != nil && m.outageAlerter != nil }

const (
	// outageStreakScan bounds the rows read to count consecutive down ticks.
	// Skips between two sessions sit inside the scan; a run cut by the bound
	// counts short, which delays an alert and never invents one.
	outageStreakScan = 500
	// outageAlertTimeout keeps a stuck channel from holding the tick.
	outageAlertTimeout = 15 * time.Second
)

// notePreCheckSkip alerts the operator when a refused tick makes an outage
// long enough, and returns the outcome to record for the tick. The
// alert goes out before the row is written: a crash between the two repeats
// one alert instead of losing it, and a failed send is retried next tick.
func (m *Manager) notePreCheckSkip(ctx context.Context, project *registry.Project, pre PreCheckResult) string {
	if pre.Dependency == "" {
		return persistence.AutonomyOutcomePreCheckSkipped
	}
	const down = persistence.AutonomyOutcomeDependencyDown
	if m.outageAlerter == nil || m.evalRepo == nil {
		return down
	}
	told, err := m.openOutage(ctx, project.ID)
	if err != nil {
		m.logger.Warn().Err(err).Str("project", project.ID).Msg("autonomy: cannot read earlier outage alerts; retrying next tick")
		return down
	}
	if told != nil {
		return down
	}
	earlier, err := m.downTicksBefore(ctx, project.ID)
	if err != nil {
		m.logger.Warn().Err(err).Str("project", project.ID).Msg("autonomy: cannot count earlier down ticks; retrying next tick")
		return down
	}
	ticks := earlier + 1
	if ticks < project.ResolvePreCheckAlertAfter() {
		return down
	}
	subject := fmt.Sprintf("Vornik: %s is not running, its %s is unreachable", project.ID, pre.Dependency)
	body := fmt.Sprintf("%d scheduled runs in a row were skipped. You get one more message when it recovers.\nLast check: %s", ticks, pre.Reason)
	if !m.sendOutageAlert(ctx, project.ID, subject, body) {
		return down
	}
	return persistence.AutonomyOutcomeDependencyDownAlerted
}

// noteDependencyUp tells the operator that an alerted outage is over. The
// pre-check must have probed the service on this tick. A failed send leaves
// the outage open, so the next passing tick tries again.
func (m *Manager) noteDependencyUp(ctx context.Context, project *registry.Project, pre PreCheckResult, start time.Time) {
	if pre.Dependency == "" || m.outageAlerter == nil || m.evalRepo == nil {
		return
	}
	told, err := m.openOutage(ctx, project.ID)
	if err != nil {
		m.logger.Warn().Err(err).Str("project", project.ID).Msg("autonomy: cannot read earlier outage alerts; retrying next tick")
		return
	}
	if told == nil {
		return
	}
	since := told.CreatedAt.UTC().Format("2006-01-02 15:04 UTC")
	subject := fmt.Sprintf("Vornik: %s can run again, its %s is reachable", project.ID, pre.Dependency)
	if !m.sendOutageAlert(ctx, project.ID, subject, "This ends the outage alerted at "+since+".") {
		return
	}
	m.recordEvaluation(ctx, evalRecord{
		projectID: project.ID,
		outcome:   persistence.AutonomyOutcomeDependencyRecovered,
		reason:    pre.Dependency + " reachable again; outage alerted at " + since,
		start:     start,
	})
}

func (m *Manager) sendOutageAlert(ctx context.Context, projectID, subject, body string) bool {
	sendCtx, cancel := context.WithTimeout(ctx, outageAlertTimeout)
	defer cancel()
	if err := m.outageAlerter.SendProjectOperator(sendCtx, projectID, subject, body); err != nil {
		m.logger.Warn().Err(err).Str("project", projectID).Msg("autonomy: outage alert not sent; retrying next tick")
		return false
	}
	return true
}

// openOutage returns the row of the alert the operator has not yet been told
// is over, or nil. Two single-row reads, so the length of a weekend's skips
// does not matter.
func (m *Manager) openOutage(ctx context.Context, projectID string) (*persistence.AutonomyEvaluation, error) {
	alerted, err := m.latestEvaluation(ctx, projectID, persistence.AutonomyOutcomeDependencyDownAlerted)
	if err != nil || alerted == nil {
		return nil, err
	}
	recovered, err := m.latestEvaluation(ctx, projectID, persistence.AutonomyOutcomeDependencyRecovered)
	if err != nil {
		return nil, err
	}
	if recovered != nil && recovered.CreatedAt.After(alerted.CreatedAt) {
		return nil, nil
	}
	return alerted, nil
}

func (m *Manager) latestEvaluation(ctx context.Context, projectID, outcome string) (*persistence.AutonomyEvaluation, error) {
	rows, err := m.evalRepo.List(ctx, persistence.AutonomyEvaluationFilter{ProjectID: &projectID, Outcome: &outcome, PageSize: 1})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// downTicksBefore counts the DEPENDENCY_DOWN rows since the last tick that
// got past the pre-check. A tick refused before the probe says nothing about
// the service, so it neither counts nor ends the run.
func (m *Manager) downTicksBefore(ctx context.Context, projectID string) (int, error) {
	rows, err := m.evalRepo.List(ctx, persistence.AutonomyEvaluationFilter{ProjectID: &projectID, PageSize: outageStreakScan})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		switch r.Outcome {
		case persistence.AutonomyOutcomeDependencyDown:
			n++
		case persistence.AutonomyOutcomePreCheckSkipped,
			persistence.AutonomyOutcomeRateLimited,
			persistence.AutonomyOutcomeBudgetBlocked:
		default:
			return n, nil
		}
	}
	return n, nil
}
