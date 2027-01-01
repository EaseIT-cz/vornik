package ui

import (
	"fmt"
	"net/http"
	"net/url"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
)

// Which messages a mission sends its operator (GitHub #1377; missions design
// 10.29): the switches of the page's settings and of the start form.

// doneSwitches is the outcome of a saved switch. Unlike the others it stands
// beside the switches, not over the settings.
const doneSwitches = "switches"

// missionSwitches backs the template missionSwitches.
type missionSwitches struct {
	Rows      []missionSwitch
	When      []missionWhen // how reports come, once they are on
	Mark      string        // Mission.SwitchMark, for the change check
	Channel   string
	Unreached bool
	Saved     bool
	Error     string
}

type missionSwitch struct {
	Name, Label, Text string
	On, Warn          bool
	To                string // what a click sends
}

type missionWhen struct {
	Mode, Label string
	On          bool
}

// channelNames are the channels as a person calls them.
var channelNames = map[string]string{"telegram": "Telegram", "slack": "Slack", "email": "e-mail"}

func (v *missionSwitches) fill(d *missions.Detail, saved bool) {
	m := d.Mission
	v.Mark, v.Unreached, v.Saved, v.Channel = m.SwitchMark(), d.Unreached, saved, channelNames[d.Channel]
	if v.Channel == "" {
		v.Channel = d.Channel
	}
	row := func(name, label, text string, on bool, onValue, offValue string) {
		to := onValue
		if on {
			to = offValue
		}
		v.Rows = append(v.Rows, missionSwitch{Name: name, Label: label, Text: text, On: on, To: to})
	}
	row("needs_you", "Needs you", "Questions, a job that waits for you, and when it cannot go on.", m.NotifyNeeds, "on", "off")
	if !m.NotifyNeeds {
		v.Rows[0].Warn, v.Rows[0].Text = true, "Off: its questions stand only in the console, and it waits until you look there."
	}
	row("reports", "Reports", "What it found: news that needs no answer, at most 10 a day.", m.ReportMode != persistence.MissionReportsNone,
		persistence.MissionReportsEach, persistence.MissionReportsNone)
	row("job_results", "Job results", "One line when a job ends or fails, with its link.", m.NotifyJobs, "on", "off")
	row("status", "Status", "When it sleeps at a limit, and when it goes on.", m.NotifyStatus, "on", "off")
	v.When = []missionWhen{{persistence.MissionReportsEach, "Each at once", m.ReportMode == persistence.MissionReportsEach},
		{persistence.MissionReportsDaily, "One summary a day, after 06:00 UTC", m.ReportMode == persistence.MissionReportsDaily}}
}

// switchesOf reads the switches a form names; ok is false when it names none.
// The form's "was" is the mark they were shown with.
func switchesOf(form url.Values) (e persistence.MissionEdit, ok bool, err error) {
	for name, field := range map[string]**bool{"needs_you": &e.Notify.NeedsYou, "job_results": &e.Notify.JobResults, "status": &e.Notify.Status} {
		if !form.Has(name) {
			continue
		}
		value := form.Get(name)
		if value != "on" && value != "off" {
			err = fmt.Errorf("%w: %s is on or off", missions.ErrInvalid, name)
		}
		on := value == "on"
		*field, ok = &on, true
	}
	if form.Has("reports") {
		mode := form.Get("reports")
		e.ReportMode, ok = &mode, true
	}
	e.WasSwitches = form.Get("was")
	return e, ok, err
}

// saveMissionSwitches stores the switches that edit names, for the mission's
// page or a list of missions. The caller has checked MissionAccess and the
// origin of the request (Server.Missions does both). An empty edit.WasSwitches
// checks for no other change.
func (s *Server) saveMissionSwitches(r *http.Request, projectID, missionID string, edit persistence.MissionEdit) error {
	_, err := s.missions.Act(r.Context(), projectID, missionID, missions.Action{
		Kind: missions.ActionEdit, Edit: edit, By: credentialsWho(r, credentialsActor(r))})
	return err
}

// missionSwitch saves what a click on the page changed. A refusal shows the
// switches as they are now, with the reason beside them.
func (s *Server) missionSwitch(w http.ResponseWriter, r *http.Request, projectID, id string, edit persistence.MissionEdit, err error) {
	if err == nil {
		err = s.saveMissionSwitches(r, projectID, id, edit)
	}
	if err == nil && r.PostForm.Get("from") == "list" {
		done := "muted"
		if edit.Notify.NeedsYou != nil && *edit.Notify.NeedsYou {
			done = "unmuted"
		}
		http.Redirect(w, r, "/ui/missions?done="+done, http.StatusSeeOther)
		return
	}
	if err == nil {
		http.Redirect(w, r, missionHref(projectID, id)+"?tab=rules&done="+doneSwitches+"#ml-tells", http.StatusSeeOther)
		return
	}
	status, _, message := api.MissionRefusal(err)
	if status == http.StatusNotFound || status == http.StatusInternalServerError {
		s.missionFailed(w, err)
		return
	}
	s.missionPage(w, r, projectID, id, status, MissionData{Tab: "rules", Switches: missionSwitches{Error: message}})
}

// silent reports that every switch is off, which is what Mute in the list sets.
func silent(m *persistence.Mission) bool {
	return !m.NotifyNeeds && !m.NotifyJobs && !m.NotifyStatus && m.ReportMode == persistence.MissionReportsNone
}

// missionStartSwitches are the choices of the start form.
type missionStartSwitches struct {
	NeedsYou, JobResults, Status bool
	Reports                      string
}

// startSwitches reads them from a form that shows them; before that, they are
// the defaults of a new mission. A box that is not ticked sends nothing.
func startSwitches(form url.Values) missionStartSwitches {
	if !form.Has("switches") {
		return missionStartSwitches{NeedsYou: true, Reports: persistence.MissionReportsNone}
	}
	v := missionStartSwitches{NeedsYou: form.Has("needs_you"), JobResults: form.Has("job_results"), Status: form.Has("status"), Reports: form.Get("reports")}
	if v.Reports == "" {
		v.Reports = persistence.MissionReportsNone
	}
	return v
}

func (v missionStartSwitches) notify() persistence.MissionNotify {
	return persistence.MissionNotify{NeedsYou: &v.NeedsYou, JobResults: &v.JobResults, Status: &v.Status}
}
