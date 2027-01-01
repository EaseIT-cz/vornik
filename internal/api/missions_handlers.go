package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taintlineage"
)

// The operator's side of missions (GitHub #1230; LLD
// 2026-12-23-missions-design.md, 10.8). Every route is an operator surface:
// an agent's key and a project-scoped key can use none of them.

// missionService is what the routes need from *missions.Service.
type missionService interface {
	Start(ctx context.Context, p missions.StartParams) (*persistence.Mission, error)
	List(ctx context.Context, projectID string) ([]*persistence.Mission, error)
	Show(ctx context.Context, projectID, id string) (*missions.Detail, error)
	Act(ctx context.Context, projectID, id string, a missions.Action) (missions.Outcome, error)
	Starters(projectID string) (missions.StarterList, error)
	FillStarter(projectID, id, workflow string, answers map[string]string) (missions.StarterCharter, error)
}

// WithMissions wires the missions routes. Without it they answer 503.
func WithMissions(m missionService) ServerOption {
	return func(s *Server) { s.missions = m }
}

const (
	maxMissionBody       = 64 << 10
	missionShownMessages = 50
)

// MissionJSON is one mission on the wire.
type MissionJSON struct {
	ID           string     `json:"id"`
	ProjectID    string     `json:"projectId"`
	Charter      string     `json:"charter"`
	Model        string     `json:"model,omitempty"` // empty: the model chat uses
	Status       string     `json:"status"`
	Turn         int64      `json:"turn"`
	Running      bool       `json:"running"`
	NextWakeAt   *time.Time `json:"nextWakeAt,omitempty"`
	NotBefore    *time.Time `json:"notBefore,omitempty"`
	Notice       string     `json:"notice,omitempty"`
	NoticeSentAt *time.Time `json:"noticeSentAt,omitempty"`
	// Reports is how its reports reach the operator: each, daily or none.
	Reports string `json:"reports"`
	// Notify has the other switches for its messages (GitHub #1377).
	Notify          persistence.MissionNotify `json:"notify"`
	DailyTokenLimit int64                     `json:"dailyTokenLimit"`
	TasksCreated    int64                     `json:"tasksCreated"`
	FailedTurns     int                       `json:"failedTurns"`
	SummarizedTo    int64                     `json:"summarizedTo,omitempty"` // the last message the summary covers
	SummaryFailures int                       `json:"summaryFailures,omitempty"`
	CreatedAt       time.Time                 `json:"createdAt"`
}

// MissionTaskJSON is one open task below a mission.
type MissionTaskJSON struct {
	ID           string `json:"id"`
	Status       string `json:"status"`
	ParentTaskID string `json:"parentTaskId,omitempty"`
}

// MissionMessageJSON is one message of the transcript.
type MissionMessageJSON struct {
	Seq       int64           `json:"seq"`
	Turn      int64           `json:"turn"`
	Kind      string          `json:"kind"`
	Content   string          `json:"content"`
	ToolCalls json.RawMessage `json:"toolCalls,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
}

// MissionDetailJSON is what `mission show` prints. Messages holds the newest
// ones; MessageCount counts all.
type MissionDetailJSON struct {
	MissionJSON
	TokensToday   int64                `json:"tokensToday"`
	PendingEvents int                  `json:"pendingEvents"`
	OpenTasks     []MissionTaskJSON    `json:"openTasks"`
	MessageCount  int                  `json:"messageCount"`
	Messages      []MissionMessageJSON `json:"messages"`
	// OutsideSources is the outside text the mission has read and no person
	// cleared (design 10.16).
	OutsideSources []MissionSourceJSON `json:"outsideSources"`
	// ReportList is what it told the operator without waiting, newest first, at
	// most 50 (GitHub #1348).
	ReportList []MissionReportJSON `json:"reportList"`
	// Unreached: no channel brings the operator its reports and questions
	// (GitHub #1361).
	Unreached bool `json:"unreached,omitempty"`
	// Channel is what brings them otherwise: telegram, slack, email.
	Channel string `json:"channel,omitempty"`
	// WriteDecisions is what the judge of mode judge said, newest first
	// (GitHub #1288).
	WriteDecisions []WriteDecisionJSON `json:"writeDecisions"`
}

// MissionReportJSON is one report. Outside: it may repeat text from an outside
// source. Delivery: waiting, sent, or off when the operator wanted no message.
type MissionReportJSON struct {
	Text      string    `json:"text"`
	Outside   bool      `json:"outside"`
	Delivery  string    `json:"delivery"`
	CreatedAt time.Time `json:"createdAt"`
}

// WriteDecisionJSON is one answer of the write judge. An empty answer means
// that the call never ended, which holds the write.
type WriteDecisionJSON struct {
	TaskID    string    `json:"taskId"`
	Surface   string    `json:"surface"`
	Action    string    `json:"action"`
	Answer    string    `json:"answer"`
	Reason    string    `json:"reason,omitempty"`
	Model     string    `json:"model"`
	Tokens    int64     `json:"tokens"`
	CreatedAt time.Time `json:"createdAt"`
}

// missionShownDecisions is how many decisions `mission show` lists.
const missionShownDecisions = 20

func (s *Server) missionDecisions(ctx context.Context, id string) ([]WriteDecisionJSON, error) {
	out := []WriteDecisionJSON{}
	if s.outsideTexts == nil {
		return out, nil
	}
	rows, err := s.outsideTexts.ForMission(ctx, id, missionShownDecisions)
	for _, d := range rows {
		out = append(out, WriteDecisionJSON{TaskID: d.TaskID, Surface: d.Surface, Action: d.Action, Answer: d.Answer, Reason: d.Reason,
			Model: d.Model, Tokens: d.Tokens, CreatedAt: d.CreatedAt})
	}
	return out, err
}

// MissionSourceJSON is one outside source: the tool that read it, what it
// read, and how it counts (low, high, unknown).
type MissionSourceJSON struct {
	Tool     string `json:"tool"`
	Ref      string `json:"ref,omitempty"`
	Severity string `json:"severity"`
}

// MissionSources lists what a mission has read, each source once.
func MissionSources(rows []persistence.MissionSource) []MissionSourceJSON {
	out := []MissionSourceJSON{}
	seen := map[MissionSourceJSON]bool{}
	add := func(s MissionSourceJSON) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, r := range rows {
		st := taintlineage.StepTaintFromBlob(r.Sources, r.RequiresReview)
		for _, s := range st.Sources {
			add(MissionSourceJSON{Tool: s.Tool, Ref: s.Ref, Severity: s.Severity.String()})
		}
		if st.Ungradable {
			add(MissionSourceJSON{Tool: "(a record that cannot be read)", Severity: taintlineage.SeverityUnknown.String()})
		}
		if st.DroppedSources > 0 {
			add(MissionSourceJSON{Tool: fmt.Sprintf("(%d more of one step)", st.DroppedSources), Severity: st.MaxSeverity.String()})
		}
	}
	return out
}

func missionJSON(m *persistence.Mission) MissionJSON {
	return MissionJSON{ID: m.ID, ProjectID: m.ProjectID, Charter: m.Charter, Model: m.Model, Status: string(m.Status),
		Turn: m.TurnNo, Running: m.LeaseExpiresAt != nil && m.LeaseExpiresAt.After(time.Now()), NextWakeAt: m.NextWakeAt, NotBefore: m.NotBefore,
		Notice: m.Notice, NoticeSentAt: m.NoticeSentAt, DailyTokenLimit: m.DailyTokenLimit,
		Reports: m.ReportMode, Notify: persistence.MissionNotify{NeedsYou: &m.NotifyNeeds, JobResults: &m.NotifyJobs, Status: &m.NotifyStatus},
		TasksCreated: m.TasksCreated, FailedTurns: m.FailedTurns, SummarizedTo: m.SummarySeq, SummaryFailures: m.SummaryFailures, CreatedAt: m.CreatedAt}
}

func missionDetailJSON(d *missions.Detail) MissionDetailJSON {
	out := MissionDetailJSON{MissionJSON: missionJSON(d.Mission), TokensToday: d.TokensToday, PendingEvents: d.Pending,
		OpenTasks: []MissionTaskJSON{}, MessageCount: len(d.Messages), Messages: []MissionMessageJSON{},
		OutsideSources: MissionSources(d.Sources), ReportList: []MissionReportJSON{}, Unreached: d.Unreached, Channel: d.Channel}
	for _, r := range d.Reports {
		out.ReportList = append(out.ReportList, MissionReportJSON{Text: r.Body, Outside: r.Outside, Delivery: r.Delivery, CreatedAt: r.CreatedAt})
	}
	for _, t := range d.OpenTasks {
		row := MissionTaskJSON{ID: t.ID, Status: string(t.Status)}
		if t.ParentTaskID != nil {
			row.ParentTaskID = *t.ParentTaskID
		}
		out.OpenTasks = append(out.OpenTasks, row)
	}
	for _, m := range d.Messages[max(0, len(d.Messages)-missionShownMessages):] {
		row := MissionMessageJSON{Seq: m.Seq, Turn: m.TurnNo, Kind: m.Kind, Content: m.Content, CreatedAt: m.CreatedAt}
		if json.Valid([]byte(m.ToolCalls)) {
			row.ToolCalls = json.RawMessage(m.ToolCalls)
		}
		out.Messages = append(out.Messages, row)
	}
	return out
}

// Missions serves /api/v1/projects/{projectId}/missions and below; rest is
// the path after "missions".
func (s *Server) Missions(w http.ResponseWriter, r *http.Request, projectID, rest string) {
	if refuseAgentTaskKey(w, r) || !s.requireOperatorScopeFor(w, r, SurfaceMissions) {
		return
	}
	if s.missions == nil {
		respondError(w, http.StatusServiceUnavailable, "MISSIONS_OFF", "missions do not run on this daemon: set missions.enabled and restart; if it is set, the daemon log says why they could not start")
		return
	}
	id, action, _ := strings.Cut(strings.Trim(rest, "/"), "/")
	switch {
	case id == "" && r.Method == http.MethodGet:
		rows, err := s.missions.List(r.Context(), projectID)
		if err != nil {
			s.missionError(w, err)
			return
		}
		if len(rows) == 0 && s.refuseUnknownProject(w, projectID) {
			return
		}
		out := make([]MissionJSON, 0, len(rows))
		for _, m := range rows {
			out = append(out, missionJSON(m))
		}
		respondJSON(w, http.StatusOK, map[string]any{"missions": out})
	case id == "" && r.Method == http.MethodPost:
		s.startMission(w, r, projectID)
	case id == "starters": // no mission has this id: they begin with msn_
		s.missionStarters(w, r, projectID, action)
	case id != "" && action == "" && r.Method == http.MethodGet:
		d, err := s.missions.Show(r.Context(), projectID, id)
		if err != nil {
			s.missionError(w, err)
			return
		}
		out := missionDetailJSON(d)
		if out.WriteDecisions, err = s.missionDecisions(r.Context(), id); err != nil {
			s.missionError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, out)
	case id != "" && action != "" && r.Method == http.MethodPost:
		s.missionAction(w, r, projectID, id, action)
	default:
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "no such missions route")
	}
}

// refuseUnknownProject answers 404 for a project that is not configured: an
// empty list reads as "it has none" for a typing mistake (GitHub #1558). Ask
// it only when the list is empty; what a removed project left stays visible.
func (s *Server) refuseUnknownProject(w http.ResponseWriter, projectID string) bool {
	if s.projectRegistry == nil || s.projectRegistry.GetProject(projectID) != nil {
		return false
	}
	respondError(w, http.StatusNotFound, "NOT_FOUND", "Project not found: "+projectID)
	return true
}

// missionStarters serves the ready-made starting points (GitHub #1345): the
// list, and the charter one makes of a person's answers. It starts nothing.
func (s *Server) missionStarters(w http.ResponseWriter, r *http.Request, projectID, name string) {
	switch {
	case name == "" && r.Method == http.MethodGet:
		list, err := s.missions.Starters(projectID)
		if err != nil {
			s.missionError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, list)
	case name != "" && r.Method == http.MethodPost:
		var body struct {
			Workflow string            `json:"workflow"`
			Answers  map[string]string `json:"answers"`
		}
		if !decodeMissionBody(w, r, &body) {
			return
		}
		filled, err := s.missions.FillStarter(projectID, name, body.Workflow, body.Answers)
		if err != nil {
			s.missionError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, filled)
	default:
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "GET lists the starting points; POST to one with its answers returns the charter")
	}
}

func (s *Server) startMission(w http.ResponseWriter, r *http.Request, projectID string) {
	var body struct {
		Charter     string                    `json:"charter"`
		Model       string                    `json:"model"`
		DailyTokens int64                     `json:"dailyTokens"`
		Reports     string                    `json:"reports"`
		Notify      persistence.MissionNotify `json:"notify"`
	}
	if !decodeMissionBody(w, r, &body) {
		return
	}
	m, err := s.missions.Start(r.Context(), missions.StartParams{ProjectID: projectID, Charter: body.Charter,
		Model: body.Model, DailyTokens: body.DailyTokens, Reports: body.Reports, Notify: body.Notify, CreatedBy: s.requestCreator(r.Context()).String()})
	if err != nil {
		s.missionError(w, err)
		return
	}
	respondJSON(w, http.StatusCreated, missionJSON(m))
}

func (s *Server) missionAction(w http.ResponseWriter, r *http.Request, projectID, id, action string) {
	who := operatorActor(r)
	a := missions.Action{Kind: action, By: persistence.AdminAuditEntry{Principal: who.Principal, Source: "api", IP: who.IP, UserAgent: who.UserAgent}}
	switch action {
	case missions.ActionSay:
		var body struct {
			Text string `json:"text"`
		}
		if !decodeMissionBody(w, r, &body) {
			return
		}
		a.Text = body.Text
	case missions.ActionEdit:
		var body struct {
			Charter     *string                   `json:"charter"`
			Model       *string                   `json:"model"`
			DailyTokens *int64                    `json:"dailyTokens"`
			Reports     *string                   `json:"reports"`
			Notify      persistence.MissionNotify `json:"notify"`
		}
		if !decodeMissionBody(w, r, &body) {
			return
		}
		a.Edit = persistence.MissionEdit{Charter: body.Charter, Model: body.Model, DailyTokenLimit: body.DailyTokens, ReportMode: body.Reports, Notify: body.Notify}
	}
	out, err := s.missions.Act(r.Context(), projectID, id, a)
	if err != nil {
		s.missionError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"id": id, "status": out.Mission.Status, "changed": out.Changed, "note": out.Note})
}

func decodeMissionBody(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMissionBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "the request body is not valid: "+err.Error())
		return false
	}
	return true
}

func (s *Server) missionError(w http.ResponseWriter, err error) {
	status, code, message := MissionRefusal(err)
	if status == http.StatusInternalServerError {
		s.logger.Error().Err(err).Msg("missions request failed")
	}
	respondError(w, status, code, message)
}

// MissionRefusal is the HTTP status, the code and the sentence for an error of
// the missions service. REST and the console answer with it.
func MissionRefusal(err error) (status int, code, message string) {
	switch {
	case errors.Is(err, persistence.ErrNotFound):
		return http.StatusNotFound, "NOT_FOUND", "no such mission in this project"
	case errors.Is(err, missions.ErrNoSuchAction):
		return http.StatusNotFound, "NOT_FOUND", "no such mission action; use say, edit, pause, resume, stop or untaint"
	case errors.Is(err, missions.ErrInvalid):
		return http.StatusBadRequest, "VALIDATION_ERROR", err.Error()
	case errors.Is(err, persistence.ErrMissionStopped):
		return http.StatusConflict, "MISSION_STOPPED", "the mission is stopped; stopping is final"
	case errors.Is(err, persistence.ErrMissionChanged):
		return http.StatusConflict, "MISSION_CHANGED", "somebody changed the mission since you opened it; nothing was saved"
	case errors.Is(err, missions.ErrQuestionChanged):
		return http.StatusConflict, "QUESTION_CHANGED", "the mission asks something else now; your answer was not sent"
	default:
		return http.StatusInternalServerError, "INTERNAL_ERROR", "the missions request failed; see the daemon's log"
	}
}

// MissionAccess decides who may use missions, on REST and in the console: 0
// lets the request in, else the status to refuse with. An agent's key is
// refused first; after it the operator surface decides (design 10.18).
func MissionAccess(r *http.Request, isAdminKey func(string) bool) int {
	if IsAgentKey(r.Context()) {
		return http.StatusForbidden
	}
	switch OperatorSurfaceAccessFor(r, isAdminKey, SurfaceMissions) {
	case OperatorSurfaceAllowed:
		return 0
	case OperatorSurfaceHidden:
		return http.StatusNotFound
	default:
		return http.StatusForbidden
	}
}
