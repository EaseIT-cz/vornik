package service

// Task 3.3 — real wiring for the Fix-It Doctor's deny-by-default action
// dispatcher (internal/fixitdoctor/dispatch.go). Each adapter here wraps
// an EXISTING rollback-capable pipeline — never a new mutation path:
//
//   - config_apply_gate -> featuredoctor.PlanEnable/ApplyEnable, the
//     SAME pipeline the admin-only /api/v1/doctor/features/{id}/enable
//     endpoint drives (internal/api/featuredoctor_enable_handler.go).
//   - config_apply, role_setting (EE) -> a DRAFT in the ControlPlaneProposal
//     ledger, which the operator console approves and applies
//     (internal/ui/admin_control_plane*.go).
//   - retry_task -> taskcancel.Retry, the SAME first-wins primitive every
//     other retry uses.
//   - set_secret -> projectdoctor.Doctor.SetSecret's own declared-names
//     gate (internal/projectdoctor/doctor.go) — this adapter does not
//     re-implement the gate, only maps its "not declared" refusal onto
//     fixitdoctor.ErrActionConflict.
//
// reprobe_integration -> ui.Server.ReprobeIntegrationLive, the SAME live
// probe path IntegrationRecheck (POST /integrations/{kind}/recheck)
// drives (internal/ui/integrations.go), wired via
// fixitIntegrationReprober (fixit_ui_bridge_adapter.go) — task 3.3 left
// this UNWIRED (nil IntegrationReprober, Dispatch failing closed with
// "not configured") because the live per-kind candidate-config resolver
// (ui.Server.currentIntegrationValues) lived behind unexported Server
// state the dispatch adapter had no seam to reach; task 3.4 adds that
// seam (internal/ui/fixit_bridge.go) and wires it here.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/controlplane"
	"vornik.io/vornik/internal/featuredoctor"
	"vornik.io/vornik/internal/fixitdoctor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/projectdoctor"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taskcancel"
)

// --- config_apply_gate (CE) ------------------------------------------------

// fixitConfigReader adapts *config.Config to featuredoctor.ConfigReader,
// mirroring api package's unexported configGateReader (kept separate —
// that type is api-package-private and this package must not reach
// into it).
type fixitConfigReader struct{ cfg *config.Config }

func (r fixitConfigReader) GateValue(key string) (any, bool) {
	return config.LookupByPath(r.cfg, key)
}

// fixitTaskLister adapts persistence.TaskRepository to
// featuredoctor.TaskLister, mirroring api package's taskListerAdapter.
type fixitTaskLister struct{ repo persistence.TaskRepository }

func (t fixitTaskLister) HasActiveTasks(ctx context.Context) (bool, error) {
	return persistence.HasActiveTasks(ctx, t.repo)
}

// fixitConfigReloaderAdapter adapts *config.ConfigReloader to
// featuredoctor.Reloader, mirroring api.configReloaderAdapter /
// ui.integrationsReloaderAdapter — the underlying reload is synchronous
// and bounded internally, so ctx is accepted but ignored.
type fixitConfigReloaderAdapter struct {
	r *config.ConfigReloader
}

func (a fixitConfigReloaderAdapter) Reload(_ context.Context) error {
	if a.r == nil {
		return nil
	}
	return a.r.Reload()
}

// fixitGatePipeline implements fixitdoctor.GatePipeline over
// featuredoctor.PlanEnable/ApplyEnable — the exact pipeline the admin
// EnableFeature endpoint drives, applied to whichever registered
// Feature declares key as one of its Gates.
type fixitGatePipeline struct {
	deps       featuredoctor.Deps
	configPath string
	reloader   featuredoctor.Reloader
}

// findGateFeature resolves key to the Feature that declares it as a
// Gate — the "only keys the registry knows as gates" restriction
// (design §5.3): a key that isn't any registered feature's gate cannot
// be applied through this pipeline at all.
func findGateFeature(key string) (featuredoctor.Feature, bool) {
	for _, f := range featuredoctor.Registry() {
		for _, g := range f.Gates {
			if g.Key == key {
				return f, true
			}
		}
	}
	return featuredoctor.Feature{}, false
}

func (p *fixitGatePipeline) Plan(ctx context.Context, key string) (string, error) {
	f, ok := findGateFeature(key)
	if !ok {
		return "", fmt.Errorf("%w: %q is not a registered feature-doctor gate", fixitdoctor.ErrActionConflict, key)
	}
	plan, err := featuredoctor.PlanEnable(ctx, f, p.deps)
	if err != nil {
		return "", err
	}
	return renderGateDiff(plan.Changes), nil
}

func (p *fixitGatePipeline) Apply(ctx context.Context, key string) (string, error) {
	f, ok := findGateFeature(key)
	if !ok {
		return "", fmt.Errorf("%w: %q is not a registered feature-doctor gate", fixitdoctor.ErrActionConflict, key)
	}
	if p.configPath == "" {
		return "", errors.New("config path not wired; cannot write gate changes")
	}
	plan, err := featuredoctor.PlanEnable(ctx, f, p.deps)
	if err != nil {
		return "", err
	}
	writer := &featuredoctor.FileConfigWriter{Path: p.configPath}
	result, err := featuredoctor.ApplyEnable(ctx, f, p.deps, plan, writer, p.reloader)
	if err != nil {
		// ApplyEnable already rolled back (Restore) before returning this
		// error — Dispatch classifies it as "failed", never "applied".
		return "", err
	}
	return result.Detail, nil
}

func renderGateDiff(changes []featuredoctor.GateChange) string {
	if len(changes) == 0 {
		return "no changes required — already at the target value"
	}
	var b strings.Builder
	for _, c := range changes {
		fmt.Fprintf(&b, "%s: %v -> %v\n", c.Key, c.From, c.To)
	}
	return b.String()
}

// --- config_apply (EE) ------------------------------------------------

// fixitConfigProposalPipeline implements fixitdoctor.ConfigProposalPipeline
// over the ledger and the renderer that Control plane uses. File records a
// DRAFT by fix_it_doctor; approving and applying it are Control plane's
// (GitHub #1632). applier is there for Rollback only.
type fixitConfigProposalPipeline struct {
	proposals  persistence.ProposalRepository
	applier    *controlplane.ApplyEngine
	configPath string
	actionizer *controlplane.Actionizer
	registry   *registry.Registry
}

// refuse is a reason the person may read (see ConfigProposalPipeline).
func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", fixitdoctor.ErrActionConflict, fmt.Sprintf(format, args...))
}

func (p *fixitConfigProposalPipeline) Check(_ context.Context, projectID string, action fixitdoctor.ProposedAction) error {
	_, err := p.render(projectID, action, false)
	if errors.Is(err, controlplane.ErrChangeNotUseful) {
		return nil // only an administrator's click says what is set now
	}
	return err
}

func (p *fixitConfigProposalPipeline) File(ctx context.Context, projectID string, action fixitdoctor.ProposedAction) (string, string, error) {
	if p.proposals == nil {
		return "", "", errors.New("control-plane proposal pipeline not wired")
	}
	rc, err := p.render(projectID, action, true)
	if errors.Is(err, controlplane.ErrChangeNotUseful) {
		return "", "", refuse("This is the current value already.")
	}
	if err != nil {
		return "", "", err
	}
	waiting, err := p.proposals.List(ctx, persistence.ProposalListFilter{
		ProjectID: projectID, ProposedBy: fixitdoctor.RoleFixItDoctor, Statuses: []string{persistence.ProposalStatusDraft}})
	if err != nil {
		return "", "", err
	}
	for _, w := range waiting {
		if w.ApplyTarget == rc.ApplyTarget && w.ApplyContent == rc.ApplyContent {
			return w.ID, w.Diff, nil
		}
	}
	evidence, err := controlplane.MergeChangeEvidence("", rc)
	if err != nil {
		return "", "", err
	}
	proposal := &persistence.ControlPlaneProposal{
		ID:           persistence.GenerateID("cpp"),
		ProjectID:    projectID,
		Kind:         persistence.ProposalKindConfig,
		BlastRadius:  rc.BlastRadius,
		Title:        "Fix-It Doctor: " + rc.Summary,
		Diff:         rc.Diff,
		Rationale:    "Proposed in the Fix-It Doctor repair chat.",
		Evidence:     evidence,
		ProposedBy:   fixitdoctor.RoleFixItDoctor,
		ApplyTarget:  rc.ApplyTarget,
		ApplyContent: rc.ApplyContent,
	}
	if err := p.proposals.Create(ctx, proposal); err != nil {
		return "", "", err
	}
	return proposal.ID, rc.Diff, nil
}

// render builds the change and reads files only, except that askModel sends a
// proposed model one request.
func (p *fixitConfigProposalPipeline) render(projectID string, action fixitdoctor.ProposedAction, askModel bool) (*controlplane.RenderedChange, error) {
	if action.Kind == fixitdoctor.ActionKindRoleSetting {
		return p.renderRole(projectID, action.Params, askModel)
	}
	return p.renderConfigKey(strings.TrimSpace(action.Params["key"]), strings.TrimSpace(action.Params["value"]))
}

// renderRole changes a role of the swarm that the chat's project uses. The
// model names the role only: another project's swarm is out of its reach.
func (p *fixitConfigProposalPipeline) renderRole(projectID string, params map[string]string, askModel bool) (*controlplane.RenderedChange, error) {
	if p.registry == nil || p.actionizer == nil {
		return nil, errors.New("role changes are not wired")
	}
	project := p.registry.GetProject(projectID)
	if project == nil {
		return nil, refuse("This chat is not about a project, so there is no role to change.")
	}
	swarm := p.registry.GetSwarm(project.SwarmID)
	if swarm == nil {
		return nil, refuse("The project's swarm %s is not loaded.", project.SwarmID)
	}
	role, value := strings.TrimSpace(params["role"]), strings.TrimSpace(params["value"])
	names := make([]string, 0, len(swarm.Roles))
	for _, r := range swarm.Roles {
		names = append(names, r.Name)
	}
	if !slices.Contains(names, role) {
		return nil, refuse("The swarm %s has no role %q. Its roles: %s.", project.SwarmID, role, strings.Join(names, ", "))
	}
	if params["setting"] == fixitdoctor.RoleSettingMaxTokens {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > controlplane.MaxRoleMaxTokens {
			return nil, refuse("maxTokens must be a whole number from 1 to %d, not %q.", controlplane.MaxRoleMaxTokens, value)
		}
		return p.actionizer.RenderRoleMaxTokens(project.SwarmID, role, n)
	}
	if p.actionizer.KnownModel == nil || !p.actionizer.KnownModel(value) {
		return nil, refuse("Vornik has no price for a model %q, so it cannot be used here.", value)
	}
	if askModel && p.actionizer.ReachableModel != nil {
		if err := p.actionizer.ReachableModel(value); err != nil {
			return nil, refuse("Vornik checked the model %s and it did not answer.", value)
		}
	}
	asked := *p.actionizer
	asked.ReachableModel = nil // asked above, or left to the click
	return asked.RenderRoleModel(project.SwarmID, role, value)
}

// renderConfigKey sets one key of config.yaml.
func (p *fixitConfigProposalPipeline) renderConfigKey(key, value string) (*controlplane.RenderedChange, error) {
	if p.configPath == "" {
		return nil, errors.New("control-plane proposal pipeline not wired")
	}
	current, err := os.ReadFile(p.configPath) //nolint:gosec // operator-configured daemon config path, not user input
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	typed, ok := scalarValue(value)
	if !ok {
		return nil, refuse("%s takes a list or a group of settings. This chat can propose a single value only.", key)
	}
	patched, _, err := config.SetYAMLKey(current, key, typed)
	if err != nil {
		return nil, refuse("The setting %s cannot be written.", key)
	}
	before, err := config.UnknownKeys(current)
	if err != nil {
		return nil, fmt.Errorf("check config keys: %w", err)
	}
	after, err := config.UnknownKeys(patched)
	if err != nil {
		return nil, fmt.Errorf("check config keys: %w", err)
	}
	if len(after) > len(before) {
		return nil, refuse("Vornik's configuration has no setting %q.", key)
	}
	// A file that needs its environment to be valid does not pass this check
	// before the change either; then the apply's reload is the check.
	if config.ValidateBytes(current) == nil && config.ValidateBytes(patched) != nil {
		return nil, refuse("Vornik's configuration check refuses %q for %s.", value, key)
	}
	rc, err := controlplane.RenderConfigFile(filepath.Base(p.configPath), current, patched, fmt.Sprintf("%s = %s", key, value))
	if err != nil {
		return nil, err
	}
	// Not the changed lines: writing the file can reformat other lines, and one
	// of those may hold a secret.
	rc.Diff = fmt.Sprintf("%s -> %s", key, value)
	return rc, nil
}

// scalarValue gives a value the type YAML reads in it, so that a number or a
// switch is not written as text (GitHub #1632). ok is false for a list or map.
func scalarValue(value string) (typed any, ok bool) {
	var v any
	if err := yaml.Unmarshal([]byte(value), &v); err != nil {
		return value, true
	}
	switch v.(type) {
	case bool, int, float64:
		return v, true
	case []any, map[string]any:
		return nil, false
	default:
		return value, true
	}
}

func (p *fixitConfigProposalPipeline) Rollback(ctx context.Context, proposalID string) error {
	if p.applier == nil {
		return errors.New("control-plane apply engine not wired")
	}
	return p.applier.Rollback(ctx, proposalID)
}

// --- retry_task ------------------------------------------------

// fixitTaskRetrier implements fixitdoctor.TaskRetrier over
// taskcancel.Retry, the same first-wins primitive every other retry uses.
type fixitTaskRetrier struct {
	tasks    persistence.TaskRepository
	teardown taskcancel.Teardown // nil when no executor runs here
}

func (t fixitTaskRetrier) Retry(ctx context.Context, projectID, taskID string) (string, error) {
	if t.tasks == nil {
		return "", errors.New("task repository not wired")
	}
	task, err := t.tasks.Get(ctx, taskID)
	if err != nil {
		if errors.Is(err, persistence.ErrNotFound) {
			return "", fmt.Errorf("%w: task not found", fixitdoctor.ErrActionConflict)
		}
		return "", err
	}
	if task.ProjectID != projectID {
		return "", fmt.Errorf("%w: task not in scope", fixitdoctor.ErrActionConflict)
	}
	terminal := map[persistence.TaskStatus]bool{
		persistence.TaskStatusFailed:    true,
		persistence.TaskStatusCancelled: true,
		persistence.TaskStatusCompleted: true,
	}
	if !terminal[task.Status] {
		return "", fmt.Errorf("%w: task is %s, not in a retryable terminal state", fixitdoctor.ErrActionConflict, task.Status)
	}
	attempt := task.Attempt + 1
	maxAttempts := task.MaxAttempts
	if attempt > maxAttempts {
		maxAttempts = attempt
	}
	transitioned, detachErr, err := taskcancel.Retry(ctx, t.tasks, t.teardown, taskID, attempt, maxAttempts)
	if err != nil {
		return "", err
	}
	if !transitioned {
		return "", fmt.Errorf("%w: task is no longer in a retryable terminal state (already retried)", fixitdoctor.ErrActionConflict)
	}
	done := fmt.Sprintf("task requeued (attempt %d)", attempt)
	if detachErr != nil {
		done += "; the subtasks of its last attempt could not be detached, so it may fail again at once"
	}
	return done, nil
}

// --- set_secret ------------------------------------------------

// fixitSecretSetter implements fixitdoctor.SecretSetter over
// projectdoctor.Doctor.SetSecret — the declared-names gate lives
// entirely inside SetSecret; this adapter only translates its
// "not declared" refusal into fixitdoctor.ErrActionConflict.
type fixitSecretSetter struct {
	doctor *projectdoctor.Doctor
}

func (s fixitSecretSetter) Set(_ context.Context, projectID, field, value string) error {
	if s.doctor == nil {
		return errors.New("project doctor not wired")
	}
	err := s.doctor.SetSecret(projectID, field, value)
	if err != nil && strings.Contains(err.Error(), "is not declared by project") {
		return fmt.Errorf("%w: %v", fixitdoctor.ErrActionConflict, err)
	}
	return err
}

// --- composition -----------------------------------------------

// wireFixItDispatcher extends svc (already built by buildFixItDoctorOrNil)
// with the task 3.3 action-dispatch pipelines. Split out of that
// constructor because projectDoctor — needed for set_secret — isn't
// built until later in initHTTPServer (see container_http.go's call
// site comment). Nil-safe throughout: any missing Container piece just
// leaves the corresponding pipeline nil, and Dispatch fails closed for
// that one ActionKind rather than panicking.
func wireFixItDispatcher(svc *fixitdoctor.Service, c *Container, projectDoctor *projectdoctor.Doctor) {
	if svc == nil || c == nil {
		return
	}
	deps := featuredoctor.Deps{
		Config:    fixitConfigReader{cfg: c.Config},
		Instincts: reposInstincts(c),
		Tasks:     reposTaskLister(c),
		Logger:    c.Logger,
	}
	reloader := fixitConfigReloaderAdapter{r: c.ConfigReloader}
	svc.GatePipeline = &fixitGatePipeline{deps: deps, configPath: c.ConfigPath, reloader: reloader}

	if c.repos != nil && c.repos.Proposals != nil {
		svc.ConfigProposals = &fixitConfigProposalPipeline{
			proposals:  c.repos.Proposals,
			applier:    c.newProposalApplier(),
			configPath: c.ConfigPath,
			actionizer: c.newActionizer(),
			registry:   c.Registry,
		}
	}
	if c.repos != nil && c.repos.Tasks != nil {
		retrier := fixitTaskRetrier{tasks: c.repos.Tasks}
		if c.Executor != nil {
			retrier.teardown = c.Executor
		}
		svc.ActionTaskRetrier = retrier
	}
	if projectDoctor != nil {
		svc.SecretSetter = fixitSecretSetter{doctor: projectDoctor}
	}
	if c.repos != nil && c.repos.AdminAudit != nil {
		svc.Audit = c.repos.AdminAudit
	}
	// Task 3.4: IntegrationReprober, wired against *Container.uiServer
	// (read lazily — see fixit_ui_bridge_adapter.go's file-level doc
	// comment; uiServer doesn't exist yet at this call site).
	svc.IntegrationReprober = fixitIntegrationReprober{c: c}
}

func reposInstincts(c *Container) persistence.InstinctRepository {
	if c.repos == nil {
		return nil
	}
	return c.repos.Instincts
}

func reposTaskLister(c *Container) featuredoctor.TaskLister {
	if c.repos == nil || c.repos.Tasks == nil {
		return nil
	}
	return fixitTaskLister{repo: c.repos.Tasks}
}
