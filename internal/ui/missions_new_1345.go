package ui

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/missions"
)

// Starting a mission in the console (GitHub #1345; missions design 10.22):
// choose a starting point, answer its questions, read and edit the charter,
// start. Plain forms, no script.

// ownCharter is the choice to write the charter oneself.
const ownCharter = "own"

// MissionNewData backs mission_new.html.
type MissionNewData struct {
	Title, CurrentPage string
	Step               string // choose, answer or charter
	Project            string
	Projects           []string
	List               missions.StarterList
	From               string // the chosen starting point, or ownCharter
	Offer              *missions.StarterOffer
	Answers            map[string]string
	Workflow           string
	Charter, Model     string
	PickModel          missionPick
	Gone               string // the wanted project, when it is not active
	TokensM            string // tokens a day in millions
	Switches           missionStartSwitches
	Error              string
}

func (s *Server) missionNew(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && !missionForm(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		_ = r.ParseForm() // only the address; what cannot be read is empty
	}
	data := s.missionNewForm(r)
	if like := typedIn(r, "like"); like != "" && r.Method != http.MethodPost {
		d, err := s.missions.Show(r.Context(), data.Project, like)
		if err != nil {
			s.missionFailed(w, err)
			return
		}
		data.From, data.Charter, data.Model, data.TokensM = ownCharter, d.Mission.Charter, d.Mission.Model, millions(d.Mission.DailyTokenLimit)
		m := d.Mission
		data.Switches = missionStartSwitches{NeedsYou: m.NotifyNeeds, JobResults: m.NotifyJobs, Status: m.NotifyStatus, Reports: m.ReportMode}
	}
	// Only a page that is opened moves to another project: a form that is sent
	// names the one the person has read.
	if r.Method != http.MethodPost && len(data.Projects) > 0 && !slices.Contains(data.Projects, data.Project) {
		data.Gone, data.Project = data.Project, data.Projects[0]
	}
	if data.Project == "" {
		data.Error = "There is no project yet. A mission needs one."
		s.renderMissionNew(w, http.StatusOK, data)
		return
	}
	var err error
	if data.List, err = s.missions.Starters(data.Project); err != nil {
		s.missionFailed(w, err)
		return
	}
	data.choose(r)
	if data.Gone != "" {
		data.Error = fmt.Sprintf("There is no active project %q now. A new one appears when the daemon has loaded it, which it does when no job runs. You can choose another one here.", data.Gone)
	}
	started, status := "", http.StatusOK
	if r.Method == http.MethodPost {
		started, err = s.missionNewDo(r, &data)
	}
	if err != nil {
		if status, _, data.Error = api.MissionRefusal(err); status == http.StatusInternalServerError {
			s.missionFailed(w, err)
			return
		}
	}
	if started != "" {
		http.Redirect(w, r, started, http.StatusSeeOther)
		return
	}
	if data.Step == "charter" {
		data.PickModel = s.pickMissionModel(s.missionModels(r), data.Model)
	}
	s.renderMissionNew(w, status, data)
}

// typedIn is one field of the form or the address.
func typedIn(r *http.Request, name string) string {
	return strings.ReplaceAll(r.Form.Get(name), "\r\n", "\n")
}

// missionNewForm is what the form or the address says, with the defaults.
func (s *Server) missionNewForm(r *http.Request) MissionNewData {
	data := MissionNewData{Title: "Start a mission", CurrentPage: "missions", Step: "choose", Project: typedIn(r, "project"), From: typedIn(r, "from"),
		Workflow: typedIn(r, "workflow"), Charter: typedIn(r, "charter"), Model: pickedModel(r.Form, "model"),
		Switches: startSwitches(r.Form), TokensM: cmp.Or(typedIn(r, "daily_tokens_m"), millions(missions.DefaultDailyTokens)), Answers: map[string]string{}}
	if s.projectReg != nil {
		for _, p := range s.projectReg.ListActiveProjects() {
			data.Projects = append(data.Projects, p.ID)
		}
	}
	if data.Project == "" && len(data.Projects) > 0 {
		data.Project = data.Projects[0]
	}
	return data
}

// choose opens the step after the choice of a starting point.
func (d *MissionNewData) choose(r *http.Request) {
	if d.From == ownCharter {
		d.Step = "charter"
	}
	for i := range d.List.Starters {
		if d.List.Starters[i].ID != d.From {
			continue
		}
		d.Offer, d.Step = &d.List.Starters[i], "answer"
		for _, q := range d.Offer.Questions {
			d.Answers[q.ID] = cmp.Or(typedIn(r, "answer_"+q.ID), q.Default)
		}
	}
}

// missionNewDo does what the pressed button says: it fills the charter in, or
// starts the mission with the charter as the person left it and returns its
// page. "Back" does nothing.
func (s *Server) missionNewDo(r *http.Request, data *MissionNewData) (string, error) {
	switch do := typedIn(r, "do"); {
	case do == "start":
		data.Step = "charter"
		limit, err := tokensOf(data.TokensM)
		if err != nil {
			return "", err
		}
		m, err := s.missions.Start(r.Context(), missions.StartParams{ProjectID: data.Project, Charter: data.Charter, Model: data.Model,
			DailyTokens: limit, Reports: data.Switches.Reports, Notify: data.Switches.notify(), CreatedBy: credentialsActor(r)})
		if err != nil {
			return "", err
		}
		return missionHref(m.ProjectID, m.ID) + "?done=started", nil
	case do == "fill" && data.Offer != nil:
		filled, err := s.missions.FillStarter(data.Project, data.From, data.Workflow, data.Answers)
		if err != nil {
			return "", err
		}
		data.Step, data.Charter, data.TokensM = "charter", filled.Charter, millions(filled.DailyTokens)
	}
	return "", nil
}

func millions(tokens int64) string { return strconv.FormatFloat(float64(tokens)/1e6, 'f', -1, 64) }

func (s *Server) renderMissionNew(w http.ResponseWriter, status int, data MissionNewData) {
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	s.render(w, "mission_new.html", data)
}

// Href is a starting point's address on this page.
func (d MissionNewData) Href(from string) string {
	return "/ui/missions/new?" + url.Values{"project": {d.Project}, "from": {from}}.Encode()
}

// Answer is what was typed for a question, or its default.
func (d MissionNewData) Answer(question string) string { return d.Answers[question] }
