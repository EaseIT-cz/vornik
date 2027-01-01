package ui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/configdrift"
	"vornik.io/vornik/internal/configlock"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/safepath"
)

// Project copies (GitHub #1225; 18-security-and-tenancy.md, Amendment
// 2026-12-21). A project user reads the swarm and workflows their projects
// use, and edits their text. The first save makes a copy the project owns
// and points the project at it; the shared definition never changes.

// copyKind is a swarm or a workflow.
type copyKind string

const (
	kindWorkflow copyKind = "workflows"
	kindSwarm    copyKind = "swarms"
)

func (k copyKind) noun() string {
	if k == kindSwarm {
		return "swarm"
	}
	return "workflow"
}

// copyIDPattern is the id pattern both kinds share (workflowIDPattern and
// swarmIDPattern are identical).
var copyIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,30}[a-z0-9]$`)

// userSaveWindow and userSaveMaxFailures bound failed user saves per
// project: five within a fixed ten-minute window, kept in memory.
const (
	userSaveWindow      = 10 * time.Minute
	userSaveMaxFailures = 5
)

// UserSaveMetrics counts failed project-user saves.
type UserSaveMetrics struct {
	FailuresTotal *prometheus.CounterVec
}

// NewUserSaveMetrics creates and registers the counter on reg.
func NewUserSaveMetrics(reg *prometheus.Registry) *UserSaveMetrics {
	m := &UserSaveMetrics{FailuresTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "vornik",
		Name:      "ui_user_save_failures_total",
		Help:      "Project-user swarm and workflow saves that failed and were rolled back or refused, by project.",
	}, []string{"project"})}
	reg.MustRegister(m.FailuresTotal)
	return m
}

// WithUserSaveMetrics wires the failed-save counter.
func WithUserSaveMetrics(m *UserSaveMetrics) ServerOption {
	return func(s *Server) { s.userSaveMetrics = m }
}

// userSaveBackoff counts failed saves per project in a fixed window.
type userSaveBackoff struct {
	mu  sync.Mutex
	win map[string]userSaveWindowCount
}

type userSaveWindowCount struct {
	start time.Time
	n     int
}

func (b *userSaveBackoff) blocked(project string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	w, ok := b.win[project]
	return ok && now.Sub(w.start) < userSaveWindow && w.n >= userSaveMaxFailures
}

func (b *userSaveBackoff) fail(project string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.win == nil {
		b.win = map[string]userSaveWindowCount{}
	}
	w := b.win[project]
	if now.Sub(w.start) >= userSaveWindow {
		w = userSaveWindowCount{start: now}
	}
	w.n++
	b.win[project] = w
}

// UserCopyView tells an edit page which project a user's save is for.
type UserCopyView struct {
	ProjectID string
	Projects  []string // the user's projects that may save this definition
	OwnCopy   bool     // the definition is ProjectID's own copy
}

func isProjectUser(r *http.Request) bool {
	return api.SessionRoleFromContext(r.Context()) == auth.RoleUser
}

// userDefinitionPath reports whether a project user may reach path: the
// reads #764 gives the instance owner, plus a POST to a definition's /edit.
// Every other path under the swarm and workflow roots stays refused.
func userDefinitionPath(method, path string) bool {
	if tenantAdminReadPath(method, path) {
		return true
	}
	if method != http.MethodPost {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) != 3 || parts[2] != "edit" {
		return false
	}
	id := parts[1]
	return id != "" && id != "." && id != ".." && (parts[0] == "swarms" || parts[0] == "workflows")
}

// serveUserDefinition handles every swarm and workflow path a project user
// reaches; the wrapper has already refused the rest.
func (s *Server) serveUserDefinition(w http.ResponseWriter, r *http.Request) {
	if s.projectReg == nil {
		http.NotFound(w, r)
		return
	}
	switch r.URL.Path {
	case "/workflows":
		s.userWorkflowsList(w, r)
		return
	case "/swarms":
		s.userSwarmsList(w, r)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if len(parts) != 3 { // the wrapper admits no other shape; never index past it
		http.NotFound(w, r)
		return
	}
	k, id, view := copyKind(parts[0]), parts[1], parts[2]
	if !s.userCanRead(r, k, id) {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPost {
		s.userDefinitionSave(w, r, k, id)
		return
	}
	s.logger.Info().Str("surface", "ui_user_read").Str("outcome", "allowed").Str("path", r.URL.Path).
		Msg("operator surface: project user read")
	switch {
	case k == kindSwarm:
		s.SwarmEdit(w, r, id)
	case view == "graph":
		s.WorkflowGraph(w, r, id)
	default:
		s.WorkflowEdit(w, r, id)
	}
}

// userProjects returns the projects in r's scope that exist, sorted by id.
func (s *Server) userProjects(r *http.Request) []*registry.Project {
	// Strict scope: an empty scope is no projects, never all of them.
	ids, ok := api.RequestScopedProjects(r)
	if !ok || s.projectReg == nil {
		return nil
	}
	var out []*registry.Project
	for _, id := range ids {
		if p := s.projectReg.GetProject(id); p != nil {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// projectReads reports whether p uses or owns the definition.
func (s *Server) projectReads(p *registry.Project, k copyKind, id string) bool {
	if s.ownerOf(k, id) == p.ID {
		return true
	}
	if k == kindSwarm {
		return p.SwarmID == id
	}
	for _, w := range s.projectReg.WorkflowsUsedBy(p) {
		if w == id {
			return true
		}
	}
	return false
}

// projectMaySave reports whether p may save the definition: its project
// file names it, or p owns it.
func (s *Server) projectMaySave(p *registry.Project, k copyKind, id string) bool {
	if s.ownerOf(k, id) == p.ID {
		return true
	}
	if k == kindSwarm {
		return p.SwarmID == id
	}
	for _, w := range registry.ProjectFileWorkflowRefs(p) {
		if w == id {
			return true
		}
	}
	return false
}

func (s *Server) ownerOf(k copyKind, id string) string {
	if k == kindSwarm {
		if sw := s.projectReg.GetSwarm(id); sw != nil {
			return sw.OwnerProject
		}
		return ""
	}
	if wf := s.projectReg.GetWorkflow(id); wf != nil {
		return wf.OwnerProject
	}
	return ""
}

func (s *Server) userCanRead(r *http.Request, k copyKind, id string) bool {
	for _, p := range s.userProjects(r) {
		if s.projectReads(p, k, id) {
			return true
		}
	}
	return false
}

// userCopyView returns the save target for a user's edit page, or nil when
// none of the user's projects may save the definition (the page is then
// read-only).
func (s *Server) userCopyView(r *http.Request, k copyKind, id string) *UserCopyView {
	v := &UserCopyView{}
	for _, p := range s.userProjects(r) {
		if s.projectMaySave(p, k, id) {
			v.Projects = append(v.Projects, p.ID)
		}
	}
	if len(v.Projects) == 0 {
		return nil
	}
	v.ProjectID = v.Projects[0]
	want := r.URL.Query().Get("projectId")
	for _, p := range v.Projects {
		if p == want {
			v.ProjectID = want
		}
	}
	v.OwnCopy = s.ownerOf(k, id) == v.ProjectID
	return v
}

// offered returns the ids a form may list for the caller to choose from. A
// caller limited to projects is not told of a definition that only other
// projects use or own, because its id often names them (GitHub #1401). What
// ships with Vornik names nobody and stays; so does what no project uses, and,
// where no baseline says what ships, everything without an owner.
func (s *Server) offered(r *http.Request, k copyKind, ids []string) []string {
	if _, limited := api.RequestScopedProjects(r); !limited {
		return ids
	}
	shipped, known := configdrift.Shipped(s.configDir())
	var out []string
	for _, id := range ids {
		if s.userCanRead(r, k, id) || s.ownerOf(k, id) == "" && (!known || shipped[string(k)+"/"+id+".md"] || !s.anyProjectUses(k, id)) {
			out = append(out, id)
		}
	}
	return out
}

// ownedElsewhere reports whether the caller is limited to projects and the
// definition belongs to another one.
func (s *Server) ownedElsewhere(r *http.Request, k copyKind, id string) bool {
	_, limited := api.RequestScopedProjects(r)
	return limited && s.ownerOf(k, id) != "" && !s.userCanRead(r, k, id)
}

func (s *Server) anyProjectUses(k copyKind, id string) bool {
	return slices.ContainsFunc(s.projectReg.ListProjects(), func(p *registry.Project) bool { return s.projectReads(p, k, id) })
}

func (s *Server) userWorkflowsList(w http.ResponseWriter, r *http.Request) {
	projects := s.userProjects(r)
	var out []*registry.Workflow
	for _, wf := range s.projectReg.ListWorkflows() {
		for _, p := range projects {
			if s.projectReads(p, kindWorkflow, wf.ID) {
				out = append(out, wf)
				break
			}
		}
	}
	s.render(w, "workflows.html", buildWorkflowsData(out, buildProjectUsage(projects)))
}

func (s *Server) userSwarmsList(w http.ResponseWriter, r *http.Request) {
	projects := s.userProjects(r)
	var out []*registry.Swarm
	for _, sw := range s.projectReg.ListSwarms() {
		for _, p := range projects {
			if s.projectReads(p, kindSwarm, sw.ID) {
				out = append(out, sw)
				break
			}
		}
	}
	s.render(w, "swarms.html", buildSwarmsData(out, buildProjectUsage(projects)))
}

// userSaveError is a refusal with its HTTP status. counts says whether it
// counts toward the back-off.
type userSaveError struct {
	code    int
	msg     string
	counts  bool
	audited bool // an undone save, already audited as rolled_back
}

func (e *userSaveError) Error() string { return e.msg }

// userDefinitionSave is a project user's POST to a definition's /edit.
func (s *Server) userDefinitionSave(w http.ResponseWriter, r *http.Request, k copyKind, id string) {
	projectID := r.URL.Query().Get("projectId")
	target, err := s.userSave(r, k, id, projectID)
	outcome := "saved"
	if err != nil {
		outcome = "refused"
		if err.counts {
			outcome = "failed"
			s.userSaveBackoff.fail(projectID, time.Now())
			if s.userSaveMetrics != nil {
				s.userSaveMetrics.FailuresTotal.WithLabelValues(projectID).Inc()
			}
		}
	}
	s.logger.Info().Str("surface", "ui_user_copy").Str("outcome", outcome).Str("project", projectID).
		Str(k.noun(), id).Str("target", target).Msg("project user definition save")
	if err != nil {
		if !err.audited {
			s.auditUserSave(r, k, id, id, projectID, "refused")
		}
		http.Error(w, err.msg, err.code)
		return
	}
	http.Redirect(w, r, "/ui/"+string(k)+"/"+target+"/edit?projectId="+url.QueryEscape(projectID)+"&saved=1", http.StatusSeeOther)
}

// userSave applies the save and returns the definition it wrote.
func (s *Server) userSave(r *http.Request, k copyKind, id, projectID string) (string, *userSaveError) {
	refuse := func(code int, format string, args ...any) *userSaveError {
		return &userSaveError{code: code, msg: fmt.Sprintf(format, args...)}
	}
	if projectID == "" {
		return "", refuse(http.StatusBadRequest, "Choose the project this edit is for.")
	}
	var p *registry.Project
	for _, sp := range s.userProjects(r) {
		if sp.ID == projectID {
			p = sp
		}
	}
	if p == nil {
		return "", refuse(http.StatusNotFound, "404 page not found")
	}
	if strings.Contains(projectID, agentns.Separator) {
		return "", refuse(http.StatusConflict, "Project %s is in an agent namespace; its definitions are changed through the agent's admin tools.", projectID)
	}
	if s.userSaveBackoff.blocked(projectID, time.Now()) {
		return "", refuse(http.StatusTooManyRequests, "Too many failed saves for project %s; try again in a few minutes.", projectID)
	}
	if err := r.ParseForm(); err != nil {
		return "", refuse(http.StatusBadRequest, "Failed to parse form: %v", err)
	}
	return s.writeUserCopy(r, k, id, projectID)
}

// sharedStepNaming returns a workflow p uses but does not own whose step
// names id, or "".
func (s *Server) sharedStepNaming(p *registry.Project, id string) string {
	for _, wid := range s.projectReg.WorkflowsUsedBy(p) {
		wf := s.projectReg.GetWorkflow(wid)
		if wf == nil || wf.OwnerProject == p.ID {
			continue
		}
		for _, ref := range registry.StepWorkflowRefs(wf) {
			if ref == id {
				return wid
			}
		}
	}
	return ""
}

// copyCandidates returns the ids a project copy of id may take: the plain
// <project>-<id> when it is a valid id, then a hashed one. Ids are never
// parsed back.
func copyCandidates(projectID, id string) []string {
	var out []string
	if plain := projectID + "-" + id; copyIDPattern.MatchString(plain) && !strings.Contains(plain, agentns.Separator) {
		out = append(out, plain)
	}
	sum := sha256.Sum256([]byte(projectID + "/" + id))
	return append(out, "copy-"+hex.EncodeToString(sum[:])[:16])
}

// pickTarget returns the definition to write and its current bytes (nil for
// a new copy).
func (s *Server) pickTarget(k copyKind, id string, p *registry.Project) (string, string, []byte, *userSaveError) {
	dir := s.configDir()
	if s.ownerOf(k, id) == p.ID {
		path, err := safepath.JoinUnder(dir, string(k), id+".md")
		if err != nil {
			return "", "", nil, &userSaveError{code: http.StatusBadRequest, msg: "Invalid id"}
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			s.logger.Warn().Err(rerr).Str("definition", id).Msg("project user save: read failed")
			return "", "", nil, &userSaveError{code: http.StatusInternalServerError, msg: "Could not read " + id + "; tell an admin."}
		}
		return id, path, data, nil
	}
	var holders []string
	for _, c := range copyCandidates(p.ID, id) {
		path, err := safepath.JoinUnder(dir, string(k), c+".md")
		if err != nil {
			continue
		}
		data, rerr := os.ReadFile(path)
		if os.IsNotExist(rerr) {
			return c, path, nil, nil
		}
		if rerr == nil {
			owner, from := definitionOwnership(data)
			if owner == p.ID && from == id {
				return c, path, data, nil
			}
		}
		holders = append(holders, c)
	}
	return "", "", nil, &userSaveError{code: http.StatusConflict,
		msg: fmt.Sprintf("The names for project %s's copy of %s (%s) are taken by other files; an admin must rename them.", p.ID, id, strings.Join(holders, ", "))}
}

// definitionOwnership reads owner_project and copied_from from a file's
// front matter, without validating the rest (a stripped file still
// answers).
func definitionOwnership(data []byte) (owner, from string) {
	fm, _, err := registry.SplitWorkflowContent(data, "copy.md")
	if err != nil {
		return "", ""
	}
	var o struct {
		Owner string `yaml:"owner_project"`
		From  string `yaml:"copied_from"`
	}
	if yaml.Unmarshal(fm, &o) != nil {
		return "", ""
	}
	return o.Owner, o.From
}

// fileEdit is one config file a save writes; old is its content before the
// save (nil when it did not exist), restored if the save is undone.
type fileEdit struct {
	path string
	data []byte
	old  []byte
}

// writeUserCopy is the save's one writer, and holds the config-write lock
// from the re-check until the save settles, including an undo and its
// reload (the UI config-write law, GitHub #676). It plans every edit first,
// writes them, reloads, and undoes them all when the reload does not settle
// with the project loaded.
func (s *Server) writeUserCopy(r *http.Request, k copyKind, id, projectID string) (string, *userSaveError) {
	unlock, lerr := configlock.LockAsWriter(r.Context())
	if lerr != nil {
		return "", &userSaveError{code: http.StatusConflict, msg: lerr.Error()}
	}
	defer unlock()
	target, edits, perr := s.planUserCopy(r, k, id, projectID)
	if perr != nil {
		return "", perr
	}
	undo := func(why string, counts bool) *userSaveError {
		var failed []string
		for _, e := range edits {
			var err error
			if e.old == nil {
				if err = os.Remove(e.path); os.IsNotExist(err) {
					err = nil
				}
			} else {
				_, err = writeProjectConfigAtomic(e.path, e.old)
			}
			if err != nil {
				failed = append(failed, e.path)
			}
		}
		outcome := "rolled_back"
		if len(failed) > 0 {
			outcome = "rollback_failed" // files of the refused save remain (GitHub #1231)
		}
		s.auditUserSave(r, k, id, target, projectID, outcome)
		u := s.undoneError(failed, why, counts)
		u.audited = true
		return u
	}
	for _, e := range edits {
		if _, err := writeProjectConfigAtomic(e.path, e.data); err != nil {
			return "", undo(err.Error(), true)
		}
	}
	res := s.applyConfigEdit(k.noun() + " " + target)
	if res.Level != "success" || s.projectReg.GetProject(projectID) == nil {
		why := res.Message
		if res.Level == "success" {
			why = "the project did not load with the change"
		}
		// A held-back reload (running tasks, another reload) is not the
		// user's failure, so it does not count toward the back-off.
		return "", undo(why, res.Level != "warning")
	}
	s.auditUserSave(r, k, id, target, projectID, "applied")
	return target, nil
}

// planUserCopy re-checks the save under the lock (a reload may have changed
// the project) and returns the definition to write and every file edit,
// each with its content before the save. It writes nothing.
func (s *Server) planUserCopy(r *http.Request, k copyKind, id, projectID string) (string, []fileEdit, *userSaveError) {
	p := s.projectReg.GetProject(projectID)
	if p == nil || !s.projectMaySave(p, k, id) {
		return "", nil, &userSaveError{code: http.StatusNotFound,
			msg: fmt.Sprintf("%s %s is not used by project %s's own settings, so it cannot be changed from here.", k.noun(), id, projectID)}
	}
	if k == kindWorkflow {
		if by := s.sharedStepNaming(p, id); by != "" {
			return "", nil, &userSaveError{code: http.StatusConflict,
				msg: fmt.Sprintf("Workflow %s is named in a step of shared workflow %s, which project %s uses; an admin must change that workflow first.", id, by, projectID)}
		}
	}
	target, targetPath, existing, perr := s.pickTarget(k, id, p)
	if perr != nil {
		return "", nil, perr
	}
	base := existing
	if base == nil {
		srcPath, err := safepath.JoinUnder(s.configDir(), string(k), id+".md")
		if err == nil {
			base, err = os.ReadFile(srcPath)
		}
		if err != nil {
			s.logger.Warn().Err(err).Str("definition", id).Msg("project user save: read failed")
			return "", nil, &userSaveError{code: http.StatusInternalServerError, msg: "Could not read " + id + "; tell an admin."}
		}
	}
	// The page showed the file it writes only when the project owns it already;
	// a first copy starts from the shared file as it is now.
	if target == id && staleForm(r, targetPath) {
		return "", nil, &userSaveError{code: http.StatusConflict, msg: "This file was changed after you opened the page. Nothing was saved. Open the page again and make your change there."}
	}
	var own []yamlPatch
	if existing == nil {
		idKey := "workflowId"
		if k == kindSwarm {
			idKey = "swarmId"
		}
		own = []yamlPatch{{Path: []string{idKey}, Value: target}, {Path: []string{"owner_project"}, Value: p.ID}, {Path: []string{"copied_from"}, Value: id}}
	}
	edited, err := applyUserTextEdits(k, base, filepath.Base(targetPath), r.Form, own)
	if err != nil {
		return "", nil, &userSaveError{code: http.StatusBadRequest, msg: err.Error(), counts: true}
	}
	edits := []fileEdit{{path: targetPath, data: edited, old: existing}}
	if target != id {
		more, err := s.repointEdits(k, p, id, target)
		if err != nil {
			s.logger.Warn().Err(err).Str("project", p.ID).Msg("project user save: repoint failed")
			return "", nil, &userSaveError{code: http.StatusInternalServerError, msg: "Could not update project " + p.ID + "'s settings; tell an admin."}
		}
		edits = append(edits, more...)
	}
	return target, edits, nil
}

// repointEdits returns the edits that point the project file, and the
// steps of the project's own workflows, from the shared definition's id to
// the copy's id.
func (s *Server) repointEdits(k copyKind, p *registry.Project, id, target string) ([]fileEdit, error) {
	path, data, err := registry.ProjectFile(s.configDir(), p.ID)
	if err != nil {
		return nil, err
	}
	var out []byte
	if k == kindSwarm {
		out, _, err = registry.RepointProjectSwarm(data, id, target)
	} else {
		out, _, err = registry.RepointProjectWorkflowRefs(data, id, target)
	}
	if err != nil {
		return nil, err
	}
	edits := []fileEdit{{path: path, data: out, old: data}}
	if k == kindSwarm {
		return edits, nil
	}
	for _, wf := range s.projectReg.ListWorkflows() {
		if wf.OwnerProject != p.ID || wf.ID == target {
			continue
		}
		wpath, err := safepath.JoinUnder(s.configDir(), "workflows", wf.ID+".md")
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(wpath)
		if err != nil {
			return nil, err
		}
		fm, body, err := registry.SplitWorkflowContent(raw, filepath.Base(wpath))
		if err != nil {
			return nil, err
		}
		nfm, n, err := registry.RepointStepWorkflowRefs(fm, id, target)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			edits = append(edits, fileEdit{path: wpath, data: registry.JoinWorkflowContent(nfm, body), old: raw})
		}
	}
	return edits, nil
}

// undoneError reloads the restored tree and returns the refusal to show.
// failed names the files the undo could not restore.
func (s *Server) undoneError(failed []string, why string, counts bool) *userSaveError {
	if len(failed) > 0 {
		s.logger.Error().Strs("files", failed).Msg("project user save: restoring the config failed")
		// Load what is on disk now, so what runs is what the files say.
		s.applyConfigEdit("partial undo of a refused project edit")
		return &userSaveError{code: http.StatusInternalServerError, counts: true,
			msg: "The change was refused (" + why + "), and restoring some files failed; tell an admin."}
	}
	msg := "The change was not applied and has been undone: " + why
	if res := s.applyConfigEdit("undo of a refused project edit"); res.Level == "error" {
		msg += " The configuration still does not load, for another reason; tell an admin."
	}
	return &userSaveError{code: http.StatusConflict, msg: msg, counts: counts}
}

func (s *Server) auditUserSave(r *http.Request, k copyKind, id, target, project, outcome string) {
	if s.adminAuditRepo == nil {
		return
	}
	after, _ := json.Marshal(map[string]string{"project": project, "source": id, "outcome": outcome})
	_ = s.adminAuditRepo.Insert(r.Context(), &persistence.AdminAuditEntry{
		Timestamp: time.Now().UTC(),
		Principal: api.RequestPrincipal(r.Context()),
		Source:    "ui",
		Action:    "ui.user_definition_save",
		Target:    k.noun() + ":" + target,
		After:     string(after),
		IP:        clientIP(r),
		UserAgent: r.UserAgent(),
	})
}

// applyUserTextEdits applies the allowlisted text fields of form to a
// definition file and the ownership patches own; every other form value is
// discarded. It refuses a result that differs from base in anything but
// those fields.
func applyUserTextEdits(k copyKind, base []byte, filename string, form url.Values, own []yamlPatch) ([]byte, error) {
	if k == kindSwarm {
		return applySwarmTextEdits(base, filename, form, own)
	}
	return applyWorkflowTextEdits(base, filename, form, own)
}

// formText returns form's value for key and whether it differs from cur.
func formText(form url.Values, key, cur string) (string, bool) {
	if _, ok := form[key]; !ok {
		return "", false
	}
	v := strings.ReplaceAll(form.Get(key), "\r\n", "\n")
	return v, strings.TrimSpace(v) != strings.TrimSpace(cur)
}

func applyWorkflowTextEdits(base []byte, filename string, form url.Values, own []yamlPatch) ([]byte, error) {
	old, err := registry.ParseWorkflowMarkdown(base, filename)
	if err != nil {
		return nil, err
	}
	content := base
	steps := make([]string, 0, len(old.Steps))
	for id := range old.Steps {
		steps = append(steps, id)
	}
	sort.Strings(steps)
	for _, id := range steps {
		if v, changed := formText(form, "stepPrompt_"+id, old.Steps[id].Prompt); changed {
			if content, err = registry.ReplaceWorkflowStepPrompt(content, filename, id, v); err != nil {
				return nil, err
			}
		}
	}
	patches := append([]yamlPatch(nil), own...)
	if v, changed := formText(form, "displayName", old.DisplayName); changed {
		patches = append(patches, yamlPatch{Path: []string{"displayName"}, Value: strings.TrimSpace(v), RemoveIfEmpty: true})
	}
	if v, changed := formText(form, "description", old.Description); changed {
		patches = append(patches, yamlPatch{Path: []string{"description"}, Value: strings.TrimSpace(v), RemoveIfEmpty: true})
	}
	if content, err = patchFrontMatter(content, filename, patches); err != nil {
		return nil, err
	}
	edited, err := registry.ParseWorkflowMarkdown(content, filename)
	if err != nil {
		return nil, err
	}
	if !sameYAML(workflowShape(old), workflowShape(edited)) {
		return nil, fmt.Errorf("the save would change more than the text fields; nothing was saved")
	}
	return content, nil
}

func applySwarmTextEdits(base []byte, filename string, form url.Values, own []yamlPatch) ([]byte, error) {
	old, err := registry.ParseSwarmMarkdown(base, filename)
	if err != nil {
		return nil, err
	}
	content := base
	for _, role := range old.Roles {
		if v, changed := formText(form, "rolePrompt_"+role.Name, role.SystemPrompt); changed {
			if content, err = registry.ReplaceSwarmRolePrompt(content, filename, role.Name, v); err != nil {
				return nil, err
			}
		}
	}
	patches := append([]yamlPatch(nil), own...)
	if v, changed := formText(form, "displayName", old.DisplayName); changed {
		patches = append(patches, yamlPatch{Path: []string{"displayName"}, Value: strings.TrimSpace(v), RemoveIfEmpty: true})
	}
	if v, changed := formText(form, "rolePrelude", old.RolePrelude); changed {
		patches = append(patches, yamlPatch{Path: []string{"rolePrelude"}, Value: v, RemoveIfEmpty: true})
	}
	if content, err = patchFrontMatter(content, filename, patches); err != nil {
		return nil, err
	}
	for _, role := range old.Roles {
		if v, changed := formText(form, "roleDescription_"+role.Name, role.Description); changed {
			if content, err = patchRoleDescription(content, filename, role.Name, strings.TrimSpace(v)); err != nil {
				return nil, err
			}
		}
	}
	edited, err := registry.ParseSwarmMarkdown(content, filename)
	if err != nil {
		return nil, err
	}
	if !sameYAML(swarmShape(old), swarmShape(edited)) {
		return nil, fmt.Errorf("the save would change more than the text fields; nothing was saved")
	}
	// Validate fills defaults in place, so it runs after the comparison.
	if err := edited.Validate(filename); err != nil {
		return nil, err
	}
	return content, nil
}

func patchFrontMatter(content []byte, filename string, patches []yamlPatch) ([]byte, error) {
	if len(patches) == 0 {
		return content, nil
	}
	fm, body, err := registry.SplitWorkflowContent(content, filename)
	if err != nil {
		return nil, err
	}
	nfm, err := applyYAMLPatches(fm, patches)
	if err != nil {
		return nil, err
	}
	return registry.JoinWorkflowContent(nfm, body), nil
}

func patchRoleDescription(content []byte, filename, role, desc string) ([]byte, error) {
	fm, body, err := registry.SplitSwarmContent(content, filename)
	if err != nil {
		return nil, err
	}
	nfm, err := applyYAMLSequenceElementPatches(fm, "roles", "name", role,
		[]yamlPatch{{Path: []string{"description"}, Value: desc, RemoveIfEmpty: true}})
	if err != nil {
		return nil, err
	}
	return registry.JoinSwarmContent(nfm, body), nil
}

// workflowShape is wf without the fields a user may change.
func workflowShape(wf *registry.Workflow) registry.Workflow {
	c := *wf
	c.ID, c.DisplayName, c.Description, c.OwnerProject, c.CopiedFrom = "", "", "", "", ""
	c.Steps = make(map[string]registry.WorkflowStep, len(wf.Steps))
	for id, st := range wf.Steps {
		st.Prompt = ""
		c.Steps[id] = st
	}
	return c
}

// swarmShape is sw without the fields a user may change.
func swarmShape(sw *registry.Swarm) registry.Swarm {
	c := *sw
	c.ID, c.DisplayName, c.RolePrelude, c.OwnerProject, c.CopiedFrom = "", "", "", "", ""
	c.Roles = make([]registry.SwarmRole, len(sw.Roles))
	for i, role := range sw.Roles {
		role.SystemPrompt, role.Description = "", ""
		c.Roles[i] = role
	}
	return c
}

// savedNotice is the banner after a user's save redirect.
func savedNotice(r *http.Request) string {
	if r.URL.Query().Get("saved") == "1" {
		return "Saved. Your project now uses its own copy; other projects are unchanged."
	}
	return ""
}

// sameYAML compares two definitions by what their files would say: parsed
// structs carry derived and unexported state that reflect.DeepEqual sees.
func sameYAML(a, b any) bool {
	x, errA := yaml.Marshal(a)
	y, errB := yaml.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}
