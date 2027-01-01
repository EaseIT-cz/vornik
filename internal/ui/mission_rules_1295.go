package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/configlock"
	"vornik.io/vornik/internal/fieldguard"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taintlineage"
)

// The guardrails on the mission page (GitHub #1295, missions design 10.18).
// They are the project's own settings, so they are written as every project
// edit is; this page adds the check for a newer edit and the second look at a
// change that loosens a rule.

// projectRules are the settings the page shows, as the project file has them.
// 0 and "" are "not set".
type projectRules struct {
	Missions struct {
		Workflows      []string `yaml:"workflows"`
		CallProjects   []string `yaml:"call_projects"`
		MaxOpenTasks   int      `yaml:"max_open_tasks"`
		MaxDraftRounds int      `yaml:"max_draft_rounds"`
	} `yaml:"missions"`
	Budget struct {
		DailyHardUSD   float64 `yaml:"daily_hard_usd"`
		MonthlyHardUSD float64 `yaml:"monthly_hard_usd"`
	} `yaml:"budget"`
	TaintLineage struct {
		Mode            string `yaml:"mode"`
		JudgeModel      string `yaml:"judge_model"`
		IncludeSubtasks bool   `yaml:"include_subtasks"`
	} `yaml:"taint_lineage"`
	Forge struct {
		Issues struct {
			Repos              []string `yaml:"repos"`
			OpenChangeRequests bool     `yaml:"open_change_requests"`
			CommentsEnabled    bool     `yaml:"comments_enabled"`
			MaxCommentsPerRun  int      `yaml:"max_comments_per_run"`
		} `yaml:"issues"`
	} `yaml:"forge"`
}

// inForce are the same settings as the daemon runs them now.
func inForce(p *registry.Project) (r projectRules) {
	r.Missions.Workflows, r.Missions.MaxOpenTasks = p.Missions.Workflows, p.Missions.MaxOpenTasks
	r.Missions.CallProjects, r.Missions.MaxDraftRounds = p.Missions.CallProjects, p.Missions.MaxDraftRounds
	r.Budget.DailyHardUSD, r.Budget.MonthlyHardUSD = p.Budget.DailyHardUSD, p.Budget.MonthlyHardUSD
	r.TaintLineage.Mode, r.TaintLineage.JudgeModel = p.TaintLineage.Mode, p.TaintLineage.JudgeModel
	r.TaintLineage.IncludeSubtasks = p.TaintLineage.IncludeSubtasks
	is := p.Forge.Issues
	r.Forge.Issues.Repos, r.Forge.Issues.OpenChangeRequests = is.Repos, is.OpenChangeRequests
	r.Forge.Issues.CommentsEnabled, r.Forge.Issues.MaxCommentsPerRun = is.CommentsEnabled, is.MaxCommentsPerRun
	return r
}

func (r projectRules) maxOpen() int {
	if r.Missions.MaxOpenTasks > 0 {
		return r.Missions.MaxOpenTasks
	}
	return persistence.MissionMaxOpenTasks
}

func (r projectRules) rounds() int {
	return registry.ProjectMissions{MaxDraftRounds: r.Missions.MaxDraftRounds}.DraftRounds()
}

// drafts reports that a mission's job can open a draft, or could be allowed to.
func (r projectRules) drafts() bool {
	return len(r.Forge.Issues.Repos) > 0 || r.Forge.Issues.OpenChangeRequests
}

// stage returns the settings under one stage of the line; nil: no such stage.
func (r projectRules) stage(name string) []any {
	switch name {
	case "jobs":
		return []any{r.Missions.MaxOpenTasks}
	case "money":
		return []any{r.Budget}
	case "decides":
		return []any{r.TaintLineage}
	case "may":
		return []any{r.Missions.Workflows, r.Missions.CallProjects, r.Missions.MaxDraftRounds, r.Forge.Issues}
	}
	return nil
}

// mark names the values a form was filled with.
func (r projectRules) mark(stage string) string {
	b, _ := json.Marshal(r.stage(stage)) // plain values
	sum := sha256.Sum256(append([]byte(stage), b...))
	return hex.EncodeToString(sum[:12])
}

// missionRules is what the page shows of them.
type missionRules struct {
	Project, SettingsHref string
	Jobs                  int
	Daily, Monthly        string // "" is no limit
	Mode, JudgeModel      string
	Inherited             bool // the mode is the daemon's
	JudgeUnnamed          bool // mode judge without a model runs as enforce
	Subtasks              bool // what a subtask read counts
	SubtasksFixed         bool // the daemon says so for every project
	Rounds                int  // on one draft before a person is asked
	Calls                 []missionCall
	Workflows             []missionWorkflow
	AnyWorkflow           bool // the project names none: all, also later ones
	OfferDrafts, Drafts   bool
	OfferComments         bool
	Comments              bool
	Pending               bool // the file and the running daemon differ
	Was                   map[string]string
}

type missionWorkflow struct {
	ID string
	On bool
}

// missionCall is a project that the jobs of a mission may call.
type missionCall struct {
	ID string
	On bool
}

func usdText(v float64) string {
	if v == 0 {
		return ""
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// rulesOf reads the project's file. An error means the page cannot edit it.
func (s *Server) rulesOf(projectID string) (*missionRules, error) {
	if s.projectReg == nil || s.configDir() == "" {
		return nil, errors.New("this daemon has no project files")
	}
	p := s.projectReg.GetProject(projectID)
	if p == nil {
		return nil, errors.New("the project is no longer active")
	}
	path, err := projectFilePath(s.configDir(), projectID)
	if err != nil {
		return nil, err
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r projectRules
	if err := yaml.Unmarshal(content, &r); err != nil {
		return nil, err
	}
	v := &missionRules{Project: projectID, SettingsHref: "/ui/projects/" + url.PathEscape(projectID) + "/settings", Jobs: r.maxOpen(),
		Daily: usdText(r.Budget.DailyHardUSD), Monthly: usdText(r.Budget.MonthlyHardUSD), Inherited: strings.TrimSpace(r.TaintLineage.Mode) == "",
		AnyWorkflow: len(r.Missions.Workflows) == 0, Drafts: r.Forge.Issues.OpenChangeRequests, Comments: r.Forge.Issues.CommentsEnabled, Was: map[string]string{}}
	mode, model := s.decider(r)
	v.Mode, v.JudgeModel = string(mode), model
	v.JudgeUnnamed = mode == taintlineage.ModeJudge && model == ""
	v.SubtasksFixed = s.missionDaemon.IncludeSubtasks
	v.Subtasks = v.SubtasksFixed || r.TaintLineage.IncludeSubtasks
	v.OfferDrafts, v.Rounds = r.drafts(), r.rounds()
	for _, id := range s.missionCallees(p, r) {
		v.Calls = append(v.Calls, missionCall{ID: id, On: slices.Contains(r.Missions.CallProjects, id)})
	}
	v.OfferComments = (len(r.Forge.Issues.Repos) > 0 && r.Forge.Issues.MaxCommentsPerRun > 0) || v.Comments
	for _, id := range s.missionWorkflows(p, r) {
		v.Workflows = append(v.Workflows, missionWorkflow{ID: id, On: v.AnyWorkflow || slices.Contains(r.Missions.Workflows, id)})
	}
	now := inForce(p)
	for _, stage := range []string{"jobs", "money", "decides", "may"} {
		v.Was[stage] = r.mark(stage)
		v.Pending = v.Pending || v.Was[stage] != now.mark(stage)
	}
	return v, nil
}

// decider is the mode as it is written, with the daemon's where the project has
// none. Unlike taintlineage.Effective it keeps a judge without a model, so that
// the page can say what is wrong with it.
func (s *Server) decider(r projectRules) (taintlineage.Mode, string) {
	model := strings.TrimSpace(r.TaintLineage.JudgeModel)
	if model == "" {
		model = strings.TrimSpace(s.taintDefaults.JudgeModel)
	}
	return taintlineage.EffectiveMode(r.TaintLineage.Mode, s.taintDefaults.Mode), model
}

// missionWorkflows are the workflows the project's team can run, and those its
// file already names.
func (s *Server) missionWorkflows(p *registry.Project, r projectRules) []string {
	roles := map[string]bool{}
	if _, sw, err := s.projectReg.GetProjectWithSwarm(p.ID); err == nil && sw != nil {
		for _, role := range sw.Roles {
			roles[role.Name] = true
		}
	}
	ids := slices.Clone(r.Missions.Workflows)
	for _, wf := range s.projectReg.ListWorkflows() {
		runs := true
		for _, step := range wf.Steps {
			runs = runs && (step.Role == "" || roles[step.Role])
		}
		if runs && !slices.Contains(ids, wf.ID) {
			ids = append(ids, wf.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// missionCallees are the active projects that p may call and that accept its
// calls, and those its file already names.
func (s *Server) missionCallees(p *registry.Project, r projectRules) []string {
	ids := slices.Clone(r.Missions.CallProjects)
	for _, other := range s.projectReg.ListActiveProjects() {
		if other.ID != p.ID && p.CanCall(other.ID) && other.AcceptsCallsFrom(p.ID) && !slices.Contains(ids, other.ID) {
			ids = append(ids, other.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// ruleRefusal is why a rule was not saved, in words for the operator.
type ruleRefusal struct {
	status int
	text   string
}

func (e *ruleRefusal) Error() string { return e.text }

func refuseRule(status int, format string, args ...any) error {
	return &ruleRefusal{status, fmt.Sprintf(format, args...)}
}

// ruleChange is one edit of the project file.
type ruleChange struct {
	patches       []yamlPatch
	before, after map[string]any
	loosens       []string // what the change means, when it loosens a rule
}

func (c *ruleChange) set(before, after any, path ...string) {
	if reflect.DeepEqual(before, after) {
		return
	}
	c.patches = append(c.patches, yamlPatch{Path: path, Value: after})
	key := strings.Join(path, ".")
	c.before[key], c.after[key] = before, after
}

var missionRuleGuard = fieldguard.Allowlist("missions", "budget", "taint_lineage", "forge")

// strictness orders the deciders; a step down loosens the rule.
var strictness = []taintlineage.Mode{taintlineage.ModeOff, taintlineage.ModeAdvisory, taintlineage.ModeJudge, taintlineage.ModeEnforce}

// ruleChangeOf reads one stage's form against the settings the file has now.
func (s *Server) ruleChangeOf(stage string, form url.Values, now projectRules, p *registry.Project) (*ruleChange, error) {
	c := &ruleChange{before: map[string]any{}, after: map[string]any{}}
	switch stage {
	case "jobs":
		n, err := strconv.Atoi(strings.TrimSpace(form.Get("max_open")))
		if err != nil || n < 1 || n > persistence.MissionMaxOpenTasks {
			return nil, refuseRule(http.StatusBadRequest, "a mission may have 1 to %d jobs open", persistence.MissionMaxOpenTasks)
		}
		if n == now.maxOpen() {
			break
		}
		if n > now.maxOpen() {
			c.loosens = append(c.loosens, fmt.Sprintf("Each mission of this project may have %d jobs open at a time, not %d.", n, now.maxOpen()))
		}
		c.set(now.Missions.MaxOpenTasks, n, "missions", "max_open_tasks")
	case "money":
		for _, f := range []struct {
			field, key, period string
			has                float64
		}{{"daily_usd", "daily_hard_usd", "day", now.Budget.DailyHardUSD}, {"monthly_usd", "monthly_hard_usd", "month", now.Budget.MonthlyHardUSD}} {
			limit := 0.0
			if text := strings.TrimSpace(form.Get(f.field)); text != "" {
				var err error
				if limit, err = strconv.ParseFloat(text, 64); err != nil || !(limit > 0) || math.IsInf(limit, 0) {
					return nil, refuseRule(http.StatusBadRequest, "a money limit is a number above 0; leave the box empty for no limit")
				}
			}
			switch {
			case limit == f.has:
			case limit == 0:
				c.loosens = append(c.loosens, map[string]string{"day": "The project has no daily limit then.", "month": "The project has no monthly limit then."}[f.period])
			case f.has > 0 && limit > f.has:
				c.loosens = append(c.loosens, fmt.Sprintf("The whole project may spend $%s a %s, not $%s.", usdText(limit), f.period, usdText(f.has)))
			}
			c.set(f.has, limit, "budget", f.key)
		}
	case "decides":
		return c, s.deciderChange(c, form, now)
	case "may":
		return c, s.permissionChange(c, form, now, p)
	}
	return c, nil
}

func (s *Server) deciderChange(c *ruleChange, form url.Values, now projectRules) error {
	mode := taintlineage.Mode(form.Get("mode"))
	if !slices.Contains(strictness, mode) {
		return refuseRule(http.StatusBadRequest, "choose who decides")
	}
	was, model := s.decider(now)
	if mode == taintlineage.ModeJudge {
		name := pickedModel(form, "judge_model")
		if name == "" {
			return refuseRule(http.StatusBadRequest, "name the second model; without a name the daemon asks you each time")
		}
		if name != model {
			c.set(now.TaintLineage.JudgeModel, name, "taint_lineage", "judge_model")
		}
		if model == "" { // it ran as enforce
			was = taintlineage.ModeEnforce
		}
		model = name
	}
	if mode != was || (now.TaintLineage.Mode != "" && string(mode) != now.TaintLineage.Mode) {
		c.set(now.TaintLineage.Mode, string(mode), "taint_lineage", "mode")
	}
	// Where the daemon counts subtasks for every project, a project's own value
	// changes nothing, and the page's box is fixed.
	if count, had := form.Get("subtasks") != "", now.TaintLineage.IncludeSubtasks; !s.missionDaemon.IncludeSubtasks {
		if had && !count {
			c.loosens = append(c.loosens, "A change is not held any more when only a subtask, or a job called in another project, read text from outside.")
		}
		c.set(had, count, "taint_lineage", "include_subtasks")
	}
	if slices.Index(strictness, mode) < slices.Index(strictness, was) {
		c.loosens = append(c.loosens, map[taintlineage.Mode]string{
			taintlineage.ModeJudge: "The model " + model + " lets a change leave without asking you, or refuses it. You are asked only when it is not sure. " +
				"It is shown the mission's goal, the change and the text from outside.",
			taintlineage.ModeAdvisory: "Nobody is asked. A change that follows text from outside leaves at once and is only marked in the record.",
			taintlineage.ModeOff:      "Nobody is asked, and nothing is marked. A change that follows text from outside leaves like any other.",
		}[mode])
	}
	return nil
}

func (s *Server) permissionChange(c *ruleChange, form url.Values, now projectRules, p *registry.Project) error {
	offered, picked := s.missionWorkflows(p, now), form["workflow"]
	allowed := []string{}
	for _, id := range offered {
		if slices.Contains(picked, id) {
			allowed = append(allowed, id)
		}
	}
	for _, id := range picked {
		if !slices.Contains(offered, id) {
			return refuseRule(http.StatusBadRequest, "this project has no workflow of that name")
		}
	}
	if len(allowed) == 0 {
		return refuseRule(http.StatusBadRequest, "choose at least one workflow; to stop new jobs, pause the mission")
	}
	was := slices.Sorted(slices.Values(now.Missions.Workflows))
	if anyBefore := len(was) == 0; (anyBefore && len(allowed) < len(offered)) || (!anyBefore && !slices.Equal(was, allowed)) {
		for _, id := range allowed {
			if !anyBefore && !slices.Contains(was, id) {
				c.loosens = append(c.loosens, "Missions of this project may also start the workflow "+id+".")
			}
		}
		c.set(now.Missions.Workflows, allowed, "missions", "workflows")
	}
	if err := s.callChange(c, form, now, p); err != nil {
		return err
	}
	if form.Has("max_rounds") {
		n, err := strconv.Atoi(strings.TrimSpace(form.Get("max_rounds")))
		if err != nil || n < 1 || n > 10 {
			return refuseRule(http.StatusBadRequest, "a mission may work 1 to 10 rounds on one draft")
		}
		if n > now.rounds() {
			c.loosens = append(c.loosens, fmt.Sprintf("A mission may work %d rounds on one draft before you are asked, not %d.", n, now.rounds()))
		}
		if n != now.rounds() {
			c.set(now.Missions.MaxDraftRounds, n, "missions", "max_draft_rounds")
		}
	}
	is := now.Forge.Issues
	drafts, comments := form.Get("drafts") != "", form.Get("comments") != ""
	if (drafts && !is.OpenChangeRequests || comments && !is.CommentsEnabled) && len(is.Repos) == 0 {
		return refuseRule(http.StatusBadRequest, "the project's file names no repositories (forge.issues.repos)")
	}
	if comments && !is.CommentsEnabled && is.MaxCommentsPerRun == 0 {
		return refuseRule(http.StatusBadRequest, "the project's file sets no comment limit (forge.issues.max_comments_per_run)")
	}
	if drafts && !is.OpenChangeRequests {
		c.loosens = append(c.loosens, "Jobs may open draft pull requests in "+strings.Join(is.Repos, ", ")+". Nobody but a person can merge them.")
	}
	if comments && !is.CommentsEnabled {
		c.loosens = append(c.loosens, fmt.Sprintf("Jobs may comment on issues, at most %d times in one run, without asking you.", is.MaxCommentsPerRun))
	}
	c.set(is.OpenChangeRequests, drafts, "forge", "issues", "open_change_requests")
	c.set(is.CommentsEnabled, comments, "forge", "issues", "comments_enabled")
	return nil
}

// callChange reads which projects the jobs may call.
func (s *Server) callChange(c *ruleChange, form url.Values, now projectRules, p *registry.Project) error {
	offered, was, calls := s.missionCallees(p, now), now.Missions.CallProjects, []string{}
	for _, id := range form["call"] {
		if !slices.Contains(offered, id) {
			return refuseRule(http.StatusBadRequest, "no project of that name accepts calls from this one")
		}
		if slices.Contains(calls, id) {
			continue
		}
		if calls = append(calls, id); !slices.Contains(was, id) {
			c.loosens = append(c.loosens, "Jobs of this project's missions may also hand work to the project "+id+", which runs it with its own rights and budget.")
		}
	}
	slices.Sort(calls)
	if !slices.Equal(slices.Sorted(slices.Values(was)), calls) {
		c.set(was, calls, "missions", "call_projects")
	}
	return nil
}

// missionConfirm is a change that loosens a rule, before it is made.
type missionConfirm struct {
	Action string // where the second button posts
	Means  []string
	Fields []missionField
}

type missionField struct{ Name, Value string }

func confirmFields(form url.Values) (out []missionField) {
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range form {
			if !yield(k) {
				return
			}
		}
	}) {
		for _, v := range form[name] {
			if name != "confirm" {
				out = append(out, missionField{name, v})
			}
		}
	}
	return out
}

// missionRule changes the rules of one stage.
func (s *Server) missionRule(w http.ResponseWriter, r *http.Request, projectID, id string) {
	if !s.uiRequireAdminMutation(w, r) {
		return
	}
	// The mission has to exist in the project, as for every action on this page.
	d, err := s.missions.Show(r.Context(), projectID, id)
	if err != nil {
		s.missionFailed(w, err)
		return
	}
	stage := r.PostForm.Get("stage")
	if (projectRules{}).stage(stage) == nil || s.projectReg == nil {
		http.NotFound(w, r)
		return
	}
	p := s.projectReg.GetProject(projectID)
	if p == nil || d.Mission.Status == persistence.MissionStopped {
		s.missionPage(w, r, projectID, id, http.StatusConflict, MissionData{Tab: "rules", Error: "the mission has ended, or its project is no longer active"})
		return
	}
	var change *ruleChange
	var refused error // the reason in its own words, without the file editor's prefix
	res, err := s.rewriteProjectYAML(r.Context(), projectID, "project "+projectID+" guardrails", func(existing []byte) ([]byte, error) {
		next, err := s.editRules(projectID, stage, r.PostForm, existing, p, &change)
		refused = err
		return next, err
	})
	if refused != nil {
		s.ruleRefused(w, r, projectID, id, change, refused)
		return
	}
	if err != nil {
		if errors.Is(err, configlock.ErrNotConfigWriter) {
			s.refuseNotConfigWriter(w, err)
			return
		}
		s.logger.Error().Err(err).Str("project_id", projectID).Msg("ui: a mission's guardrail could not be saved")
		s.missionPage(w, r, projectID, id, http.StatusInternalServerError, MissionData{Tab: "rules", Error: "the project's file could not be written; the daemon's log says why"})
		return
	}
	done := map[string]string{"success": "rules", "warning": "rules-later", "error": "rules-failed"}[res.Level]
	if !s.auditRules(r, projectID, change) {
		done = "rules-unrecorded"
	}
	http.Redirect(w, r, missionHref(projectID, id)+"?tab=rules&done="+done, http.StatusSeeOther)
}

var errRuleConfirm = errors.New("the change loosens a rule")

// editRules returns the project file with one stage's rules changed. It runs in
// the config-write lock, so the values it compares are the ones it replaces.
func (s *Server) editRules(projectID, stage string, form url.Values, existing []byte, p *registry.Project, out **ruleChange) ([]byte, error) {
	var now projectRules
	if err := yaml.Unmarshal(existing, &now); err != nil {
		return nil, refuseRule(http.StatusConflict, "the project's file is not valid YAML now; repair it first")
	}
	if now.mark(stage) != form.Get("was") {
		return nil, refuseRule(http.StatusConflict, "these rules were changed since you opened this page; the current ones are shown now")
	}
	change, err := s.ruleChangeOf(stage, form, now, p)
	if err != nil {
		return nil, err
	}
	*out = change
	if len(change.patches) == 0 {
		return nil, refuseRule(http.StatusBadRequest, "there is nothing to change")
	}
	if len(change.loosens) > 0 && form.Get("confirm") != "1" {
		return nil, errRuleConfirm
	}
	if err := missionRuleGuard.Check(topLevelPatchKeys(change.patches)); err != nil {
		return nil, err
	}
	next, err := applyYAMLPatches(existing, change.patches)
	if err != nil {
		return nil, refuseRule(http.StatusConflict, "%s", err.Error())
	}
	if err := validateProjectConfigEdit(s.configDir(), projectID, next); err != nil {
		return nil, refuseRule(http.StatusBadRequest, "the project would not be valid: %s", err.Error())
	}
	return next, nil
}

func (s *Server) ruleRefused(w http.ResponseWriter, r *http.Request, projectID, id string, change *ruleChange, err error) {
	if errors.Is(err, errRuleConfirm) {
		s.missionPage(w, r, projectID, id, http.StatusOK, MissionData{Tab: "rules",
			Confirm: &missionConfirm{Action: missionHref(projectID, id) + "/rules", Means: change.loosens, Fields: confirmFields(r.PostForm)}})
		return
	}
	status := http.StatusInternalServerError
	var refusal *ruleRefusal
	if errors.As(err, &refusal) {
		status = refusal.status
	}
	s.missionPage(w, r, projectID, id, status, MissionData{Tab: "rules", Error: err.Error()})
}

// auditRules records what was changed; false when it could not.
func (s *Server) auditRules(r *http.Request, projectID string, change *ruleChange) bool {
	if s.adminAuditRepo == nil {
		return false
	}
	before, _ := json.Marshal(change.before) // plain values
	after, _ := json.Marshal(change.after)
	entry := credentialsWho(r, credentialsActor(r))
	entry.Action, entry.Target, entry.Before, entry.After = "project.guardrails.save", projectID, string(before), string(after)
	if err := s.adminAuditRepo.Insert(r.Context(), &entry); err != nil {
		s.logger.Error().Err(err).Str("project_id", projectID).Msg("ui: a guardrail was changed and the change could not be recorded")
		return false
	}
	return true
}

// tokensOf reads a daily token limit in millions.
func tokensOf(text string) (int64, error) {
	m, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil || !(m > 0) || m > 1e6 {
		return 0, fmt.Errorf("%w: the daily token limit is a number of millions above 0", missions.ErrInvalid)
	}
	return int64(math.Round(m * 1e6)), nil
}
