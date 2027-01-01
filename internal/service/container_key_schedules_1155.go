package service

// GitHub #1155: schedules a broker key proposes, approved on the phone
// (agent-administered design §17.8). The tools and the checks are
// internal/api; this file is their approval, their scheduler and their page.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/brokerschedule"
	"vornik.io/vornik/internal/persistence"
)

// keySchedulesWired is the one condition for these schedules to exist.
func (c *Container) keySchedulesWired() bool {
	return c.Config != nil && c.Registry != nil && c.repos != nil && c.repos.BrokerKeySchedules != nil &&
		c.repos.APIKeys != nil && c.approverDeviceService() != nil
}

// keySchedulesEnabled is agent_admin.enabled, read per call.
func (c *Container) keySchedulesEnabled() bool {
	return c.Config != nil && c.Config.AgentAdmin.IsEnabled()
}

var errAPIServerNotRunning = errors.New("the API server is not running")

// applyKeySchedule is the broker_schedule effect: it activates the stored
// schedule whose document is the one the person approved. A key that may not
// run it at this moment is told apart from a failed read, which is retried.
func (c *Container) applyKeySchedule(ctx context.Context, r persistence.AgentApprovalRequestRow) error {
	permanent := func(why string) error { return fmt.Errorf("%w: %s", approverdevice.ErrPermanent, why) }
	d, err := brokerschedule.ParseKeyDoc(r.Rendered, r.RenderedSHA256)
	if err != nil {
		return permanent(err.Error())
	}
	row, err := c.repos.BrokerKeySchedules.Get(ctx, d.ScheduleID)
	if errors.Is(err, persistence.ErrNotFound) {
		return permanent("the schedule no longer exists")
	}
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if row.State == persistence.BrokerKeySchedulePending { // a re-applied approval finds it active
		if d.Until != nil && !d.Until.After(now) {
			return permanent("the schedule's end has passed")
		}
		if c.apiServer == nil {
			return errAPIServerNotRunning
		}
		err := c.apiServer.CheckKeySchedule(ctx, row)
		switch {
		case errors.Is(err, brokerschedule.ErrBlocked), errors.Is(err, brokerschedule.ErrInputs), errors.Is(err, brokerschedule.ErrDocChanged):
			return permanent(err.Error())
		case err != nil:
			return err
		}
	}
	err = c.repos.BrokerKeySchedules.Activate(ctx, d.ScheduleID, r.RenderedSHA256, r.DecidedByDevice, d.Replaces, api.KeyScheduleMaxActive, now)
	switch {
	case errors.Is(err, persistence.ErrBrokerKeyScheduleLimit):
		return permanent(fmt.Sprintf("the key already has %d schedules; stop one and ask again", api.KeyScheduleMaxActive))
	case errors.Is(err, persistence.ErrBrokerKeyScheduleNoTransition):
		return permanent("the schedule was removed before it was approved")
	case err != nil:
		return err
	}
	c.Logger.Info().Str("schedule", d.ScheduleID).Str("workflow", d.WorkflowID).Str("request_id", r.ID).
		Str("device", r.DecidedByDevice).Msg("a broker key's schedule was approved")
	return nil
}

// describeKeySchedule is the approval page's plain view, from the document.
func (c *Container) describeKeySchedule(r persistence.AgentApprovalRequestRow) *approverdevice.Description {
	d, err := brokerschedule.ParseKeyDoc(r.Rendered, r.RenderedSHA256)
	sched, serr := d.Schedule()
	if err != nil || serr != nil {
		return &approverdevice.Description{Summary: "A schedule whose details cannot be read.", Level: agentadmin.LevelHigh,
			Reasons: []string{"It cannot be applied; reject it."}}
	}
	reasons := []string{"It runs without asking you again. You can stop it on this phone, under Scheduled runs."}
	if d.Until != nil {
		reasons = append(reasons, "It ends "+scheduleTime(*d.Until, d.Timezone)+".")
	} else {
		reasons = append(reasons, "It has no end date.")
	}
	if next := nextKeyScheduleRuns(d, time.Now(), 3); len(next) > 0 {
		reasons = append(reasons, "The next runs, if you approve now: "+strings.Join(next, "; ")+".")
	}
	reasons = append(reasons, "Every run gets these inputs: "+string(d.Inputs))
	if d.NotifyURL != "" {
		reasons = append(reasons, "It tells "+d.NotifyURL+" when a run ends or needs you: the run's id, state and workflow, never its content.")
	}
	if d.Replaces != "" {
		reasons = append(reasons, "It replaces "+d.ReplacesText+", which then stops.")
	}
	level := agentadmin.LevelMedium
	if c.Registry != nil {
		if wf := c.Registry.GetWorkflow(d.WorkflowID); wf != nil && wf.Broker != nil && len(wf.Broker.Proposes) > 0 {
			level = agentadmin.LevelHigh
			reasons = append(reasons, "Its runs can propose changes to a connected service. Each one asks you, unless a standing approval covers it.")
		}
	}
	return &approverdevice.Description{Level: level, Reasons: reasons,
		Summary: fmt.Sprintf("%q asks to run %q in project %q automatically, %s.", d.KeyName, d.WorkflowID, d.ProjectID, agentadmin.DescribeSchedule(sched))}
}

// nextKeyScheduleRuns is the next n slots after now, in the schedule's zone.
func nextKeyScheduleRuns(d brokerschedule.KeyDoc, now time.Time, n int) []string {
	var out []string
	for range n {
		next := api.NextKeyScheduleRun(d, now)
		if next == nil {
			break
		}
		out = append(out, scheduleTime(*next, d.Timezone))
		now = *next
	}
	return out
}

func scheduleTime(t time.Time, zone string) string {
	if loc, err := time.LoadLocation(zone); err == nil {
		t = t.In(loc)
	}
	return t.Format("Mon 2 Jan 2006 15:04 MST")
}

// keyScheduleSource lists the approved schedules for the scheduler.
type keyScheduleSource struct{ c *Container }

// Scheduled implements brokerschedule.Source. A schedule whose end passed the
// catch-up window ago is stopped here, so it no longer counts as active.
func (s keyScheduleSource) Scheduled(ctx context.Context) ([]brokerschedule.Entry, error) {
	if !s.c.keySchedulesEnabled() {
		return nil, nil
	}
	rows, err := s.c.repos.BrokerKeySchedules.ListActive(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	out := make([]brokerschedule.Entry, 0, len(rows))
	for _, row := range rows {
		d, err := brokerschedule.ParseKeyDoc(row.Doc, row.DocSHA256)
		if err != nil || row.ApprovedAt == nil {
			s.c.Logger.Error().Err(err).Str("schedule", row.ID).Msg("broker schedule: a stored schedule is not the approved one; it does not run")
			continue
		}
		e := brokerschedule.Entry{ScheduleID: row.ID, WorkflowID: d.WorkflowID, Cron: d.Cron, Timezone: d.Timezone,
			Approved: true, ApprovedAt: *row.ApprovedAt}
		if d.Until != nil {
			if now.Sub(*d.Until) > brokerschedule.DefaultWindow {
				if _, err := s.c.repos.BrokerKeySchedules.Stop(ctx, row.ID, brokerschedule.StoppedByEnd, now); err != nil {
					s.c.Logger.Warn().Err(err).Str("schedule", row.ID).Msg("broker schedule: an ended schedule could not be closed; it does not run")
				}
				continue
			}
			e.Until = *d.Until
		}
		out = append(out, e)
	}
	return out, nil
}

// keyScheduleFirer reads c.apiServer at fire time, as scheduleFirer does.
type keyScheduleFirer struct{ c *Container }

// FireScheduledBroker implements brokerschedule.Firer; id is the schedule's.
func (f keyScheduleFirer) FireScheduledBroker(ctx context.Context, id, key string) (string, error) {
	if f.c.apiServer == nil {
		return "", errAPIServerNotRunning
	}
	return f.c.apiServer.FireKeySchedule(ctx, id, key)
}

// keySchedulePages backs the phone's Scheduled runs page.
type keySchedulePages struct{ c *Container }

// List implements approverdevice.SchedulePages.
func (p keySchedulePages) List(ctx context.Context) ([]approverdevice.ScheduleView, error) {
	rows, err := p.c.repos.BrokerKeySchedules.ListActive(ctx)
	if err != nil {
		return nil, err
	}
	var out []approverdevice.ScheduleView
	for i := range rows {
		row := &rows[i]
		v := approverdevice.ScheduleView{ID: row.ID, Workflow: row.WorkflowID, Project: row.ProjectID, Key: row.APIKeyID}
		d, err := brokerschedule.ParseKeyDoc(row.Doc, row.DocSHA256)
		if err == nil {
			v.Key, v.NotifyURL, v.Until, v.Inputs = d.KeyName, d.NotifyURL, d.Until, string(d.Inputs)
			if sched, serr := d.Schedule(); serr == nil {
				v.When = agentadmin.DescribeSchedule(sched)
			}
			if p.c.apiServer == nil {
				err = errAPIServerNotRunning
			} else {
				err = p.c.apiServer.CheckKeySchedule(ctx, row)
			}
		}
		if err != nil {
			v.Blocked = err.Error()
		} else {
			v.NextRun = api.NextKeyScheduleRun(d, time.Now())
		}
		out = append(out, v)
	}
	return out, nil
}

// Stop implements approverdevice.SchedulePages.
func (p keySchedulePages) Stop(ctx context.Context, id, deviceID string) (bool, error) {
	stopped, err := p.c.repos.BrokerKeySchedules.Stop(ctx, id, "device:"+deviceID, time.Now().UTC())
	if stopped {
		p.c.Logger.Info().Str("schedule", id).Str("device", deviceID).Msg("a broker key's schedule was stopped on the phone")
	}
	return stopped, err
}
