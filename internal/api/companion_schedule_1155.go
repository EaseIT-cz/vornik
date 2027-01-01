package api

// GitHub #1155: a broker key proposes a schedule for a workflow it may
// delegate, a person approves it on the paired phone, and it runs as a
// delegation of that key would (agent-administered design §17.8).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/brokerschedule"
	"vornik.io/vornik/internal/companionpush"
	"vornik.io/vornik/internal/cronexpr"
	"vornik.io/vornik/internal/egressscan"
	"vornik.io/vornik/internal/httpx/urlhost"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/taskcreate"
)

// Bounds of one key's schedules (§17.8).
const (
	KeyScheduleMaxActive        = 10
	keyScheduleMaxPending       = 3
	keyScheduleMaxHourly        = 10
	keyScheduleMaxInputBytes    = 2048
	keyScheduleMaxNotifyURLSize = 2048
	keyScheduleListed           = 20 // beside the active ones
	keyScheduleIDPrefix         = "bks"
)

// KeyScheduleApprovals is the approver-device service as the tools use it.
type KeyScheduleApprovals interface {
	DeviceExists(ctx context.Context) (bool, error)
	FileRequestCapped(ctx context.Context, r persistence.AgentApprovalRequestRow, limit persistence.ApprovalCap) error
	Request(ctx context.Context, id string) (*persistence.AgentApprovalRequestRow, error)
	Withdraw(ctx context.Context, id, by, reason string) (approverdevice.WithdrawResult, error)
}

// KeyScheduleConfig wires the schedule tools and their fire.
type KeyScheduleConfig struct {
	Repo      persistence.BrokerKeyScheduleRepository
	Approvals KeyScheduleApprovals
	Origin    string      // the public origin of approval links
	Enabled   func() bool // read per call; the daemon passes agent_admin.enabled
}

// on reports whether schedules may be proposed and run.
func (c *KeyScheduleConfig) on() bool { return c != nil && c.Enabled() }

// WithKeySchedules wires propose_schedule, list_schedules and remove_schedule.
func WithKeySchedules(c KeyScheduleConfig) ServerOption {
	return func(srv *Server) { srv.keySchedules = &c }
}

var companionScheduleTools = map[string]bool{"propose_schedule": true, "list_schedules": true, "remove_schedule": true}

var errSchedulesOff = errors.New("SCHEDULE_UNAVAILABLE: this daemon does not run schedules for companion keys")

// errScheduleKeyKind is the gate's refusal for any key but an ordinary one of
// a broker project.
func errScheduleKeyKind(tool string, agentAdmin bool) error {
	if agentAdmin {
		return fmt.Errorf("SCHEDULE_KEY_KIND: %s is not available to an agent admin key; give the workflow a schedule with define_workflow", tool)
	}
	return fmt.Errorf("SCHEDULE_KEY_KIND: %s is available to a key of a broker project only", tool)
}

type proposeScheduleArgs struct {
	Workflow string          `json:"workflow"`
	Cron     string          `json:"cron"`
	Timezone string          `json:"timezone"`
	Inputs   json.RawMessage `json:"inputs"`
	Until    string          `json:"until"`
	Notify   *struct {
		URL string `json:"url"`
		// Token and Credential are declared to be refused by name.
		Token      string `json:"token"`
		Credential string `json:"credential"`
	} `json:"notify"`
	Replaces string `json:"replaces"`
}

type removeScheduleArgs struct {
	ID string `json:"id"`
}

func companionScheduleToolDefs() []mcpToolDef {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	return []mcpToolDef{
		{
			Name: "propose_schedule",
			Description: "Ask the user to let Vornik run one of your workflows on a schedule, unattended. The user approves the exact schedule " +
				"and inputs on their phone; nothing runs before that. Answers {id, state: pending_approval, schedule, approval_url}. " +
				"A schedule never changes: to change one, propose the new one with `replaces`; the old one runs until the new one is approved. " +
				"Runs count against your budget as a delegation does. At most hourly.",
			InputSchema: map[string]any{
				"type": "object", "additionalProperties": false,
				"properties": map[string]any{
					"workflow": str("A workflow catalog shows you."),
					"cron":     str("Five fields: minute hour day-of-month month day-of-week, for example \"0 7 * * *\"."),
					"timezone": str("The IANA zone the cron is read in, for example \"Europe/Prague\". Default UTC."),
					"inputs":   map[string]any{"type": "object", "description": "The same inputs for every run, matching the workflow's input_schema."},
					"until":    str("Optional: the schedule ends at this RFC 3339 time. Without it the schedule has no end."),
					"notify": map[string]any{
						"type": "object", "additionalProperties": false,
						"properties":  map[string]any{"url": str("An http(s) URL the daemon can reach.")},
						"required":    []string{"url"},
						"description": "Optional: Vornik POSTs {task_id, state, schedule} here when a run ends or needs the user; schedule is the workflow id. No bearer is sent.",
					},
					"replaces": str("Optional: the id of your schedule that stops when this one is approved."),
				},
				"required": []string{"workflow", "cron", "inputs"},
			},
		},
		{
			Name: "list_schedules",
			Description: "This key's schedules: every active one and the newest others, each with its state (pending_approval, active, blocked, ended, " +
				"stopped, rejected, expired, withdrawn, failed), next run and last run. list {task_type: <schedule id>} lists its runs.",
			InputSchema: map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{}},
		},
		{
			Name:        "remove_schedule",
			Description: "Stop one of this key's schedules, or withdraw its proposal. Takes effect at once and needs no approval. A run already started goes on.",
			InputSchema: map[string]any{
				"type": "object", "additionalProperties": false,
				"properties": map[string]any{"id": str("The schedule id.")},
				"required":   []string{"id"},
			},
		},
	}
}

// keyScheduleRun is what a run of a schedule needs, once every check passed.
type keyScheduleRun struct {
	key     *persistence.APIKey
	wf      *registry.Workflow
	project *registry.Project
	inputs  map[string]any
}

// checkKeySchedule judges whether key may run d now: it is the one check a
// proposal, its approval, every fire and list_schedules' blocked state use.
// ErrBlocked is the key's authority, ErrInputs the inputs.
func (s *Server) checkKeySchedule(ctx context.Context, key *persistence.APIKey, d brokerschedule.KeyDoc) (*keyScheduleRun, error) {
	if !s.keySchedules.on() {
		return nil, brokerschedule.Blocked("schedules are switched off on this daemon")
	}
	var owner auth.OwnerAccessCheck
	if s.accounts != nil {
		owner = s.accounts.KeyOwnerAccess
	}
	if err := auth.AdmitKeyRow(ctx, key, owner); err != nil {
		return nil, brokerschedule.Blocked("the key is revoked or expired, or its owner may no longer use the project")
	}
	if key.AgentAdmin || key.ProjectID != d.ProjectID || !s.isBrokerProjectKey(key) {
		return nil, brokerschedule.Blocked("the key no longer belongs to the schedule's broker project")
	}
	if err := s.gateCompanionTool(key, "delegate"); err != nil {
		return nil, brokerschedule.Blocked("the key may no longer delegate")
	}
	if !keyAllowsWorkflow(key, d.WorkflowID) {
		return nil, brokerschedule.Blocked("the key may no longer run this workflow")
	}
	wf, project, err := s.brokerDelegable(key, delegateArgs{Workflow: d.WorkflowID})
	if err != nil {
		return nil, brokerschedule.Blocked(err.Error())
	}
	inputs, err := validateBrokerInputs(wf, d.Inputs)
	if err != nil {
		return nil, fmt.Errorf("%w (%s)", brokerschedule.ErrInputs, err.Error())
	}
	return &keyScheduleRun{key: key, wf: wf, project: project, inputs: inputs}, nil
}

// CheckKeySchedule is checkKeySchedule for a stored schedule: it verifies the
// stored document and reads the key as it is now. An error that is neither
// ErrBlocked, ErrInputs nor ErrDocChanged is a failed read.
func (s *Server) CheckKeySchedule(ctx context.Context, row *persistence.BrokerKeySchedule) error {
	_, _, err := s.loadKeySchedule(ctx, row)
	return err
}

func (s *Server) loadKeySchedule(ctx context.Context, row *persistence.BrokerKeySchedule) (brokerschedule.KeyDoc, *keyScheduleRun, error) {
	d, err := brokerschedule.ParseKeyDoc(row.Doc, row.DocSHA256)
	if err != nil {
		return d, nil, err
	}
	if s.apiKeyRepo == nil {
		return d, nil, errors.New("no key store")
	}
	key, err := s.apiKeyRepo.GetByID(ctx, row.APIKeyID)
	if errors.Is(err, persistence.ErrNotFound) {
		return d, nil, brokerschedule.Blocked("the key no longer exists")
	}
	if err != nil {
		return d, nil, fmt.Errorf("read the schedule's key: %w", err)
	}
	run, err := s.checkKeySchedule(ctx, key, d)
	return d, run, err
}

// FireKeySchedule creates the task of one slot of an approved schedule, as the
// key's delegation would, and returns the first task when the slot is fired
// again.
func (s *Server) FireKeySchedule(ctx context.Context, scheduleID, idempotencyKey string) (string, error) {
	if !s.keySchedules.on() {
		return "", brokerschedule.Blocked("schedules are switched off on this daemon")
	}
	row, err := s.keySchedules.Repo.Get(ctx, scheduleID)
	if err != nil {
		return "", fmt.Errorf("read schedule %s: %w", scheduleID, err)
	}
	if row.State != persistence.BrokerKeyScheduleActive {
		return "", brokerschedule.Blocked("it is " + row.State)
	}
	d, run, err := s.loadKeySchedule(ctx, row)
	if err != nil {
		return "", err
	}
	release, err := s.checkCompanionKeyBudget(ctx, run.key, run.project.ID, idempotencyKey)
	if err != nil {
		return "", fmt.Errorf("%w: %v", brokerschedule.ErrBudget, err)
	}
	defer release()
	// The schedule's id is the task type, so list {task_type} finds its runs.
	task, err := s.createBrokerTask(ctx, brokerTaskParams{wf: run.wf, project: run.project, inputs: run.inputs, key: run.key,
		taskType: row.ID, source: persistence.TaskCreationSourceScheduled, idemKey: idempotencyKey})
	if err != nil {
		if ce := taskcreate.AsError(err); ce != nil && ce.Reason == taskcreate.ReasonSetupIncomplete {
			return "", fmt.Errorf("%w (%s)", brokerschedule.ErrSetupIncomplete, ce.Message)
		}
		return "", err
	}
	if d.NotifyURL != "" {
		s.registerSchedulePush(ctx, task.ID, run.project, &registry.ScheduleNotify{URL: d.NotifyURL})
	}
	return task.ID, nil
}

func (s *Server) companionToolProposeSchedule(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	var args proposeScheduleArgs
	if err := decodeToolArgs("propose_schedule", raw, &args); err != nil {
		return "", err
	}
	if !s.keySchedules.on() {
		return "", errSchedulesOff
	}
	now := time.Now().UTC()
	d, err := s.keyScheduleDoc(ctx, key, args, now)
	if err != nil {
		return "", err
	}
	paired, err := s.keySchedules.Approvals.DeviceExists(ctx)
	if err != nil {
		return "", fmt.Errorf("propose_schedule: %w", err)
	}
	if !paired {
		return "", errors.New("SCHEDULE_NO_APPROVER: no phone is paired with Vornik, so nobody can approve a schedule; the user pairs one with `vornikctl pair-device`")
	}
	doc, sum, err := d.Canonical()
	if err != nil {
		return "", fmt.Errorf("propose_schedule: %w", err)
	}
	sched, err := d.Schedule()
	if err != nil {
		return "", fmt.Errorf("SCHEDULE_INVALID: %s", err.Error())
	}
	words := agentadmin.DescribeSchedule(sched)
	req := persistence.AgentApprovalRequestRow{
		ID: persistence.GenerateID("apr"), Namespace: "broker-key:" + key.ID, Kind: persistence.ApprovalKindBrokerSchedule,
		// This sentence is pushed to the operator's channel: no inputs, no URL.
		Sentence: fmt.Sprintf("%q asks to run %q automatically, %s.", d.KeyName, d.WorkflowID, words),
		Rendered: doc, RenderedSHA256: sum, Status: persistence.ApprovalPending,
		CreatedAt: now, ExpiresAt: now.Add(approverdevice.RequestTTL),
	}
	err = s.keySchedules.Approvals.FileRequestCapped(ctx, req, persistence.ApprovalCap{
		MaxPending: keyScheduleMaxPending, MaxRecent: keyScheduleMaxHourly, Since: now.Add(-time.Hour)})
	switch {
	case errors.Is(err, persistence.ErrApprovalCapPending):
		return "", fmt.Errorf("SCHEDULE_LIMIT: %d proposals already wait for the user; remove one or wait for a decision", keyScheduleMaxPending)
	case errors.Is(err, persistence.ErrApprovalCapRecent):
		return "", fmt.Errorf("SCHEDULE_LIMIT: %d proposals in the last hour; try again later", keyScheduleMaxHourly)
	case err != nil:
		return "", fmt.Errorf("propose_schedule: the approval could not be filed: %w", err)
	}
	// After the request, so a refused proposal leaves no row. An approval of a
	// request with no row applies nothing.
	if err := s.keySchedules.Repo.Create(ctx, persistence.BrokerKeySchedule{ID: d.ScheduleID, ProjectID: d.ProjectID, APIKeyID: key.ID,
		WorkflowID: d.WorkflowID, RequestID: req.ID, Doc: doc, DocSHA256: sum, CreatedAt: now}); err != nil {
		s.withdrawKeySchedule(ctx, req.ID, "the schedule could not be stored")
		return "", fmt.Errorf("propose_schedule: the schedule could not be stored: %w", err)
	}
	s.logger.Info().Str("key_id", key.ID).Str("schedule", d.ScheduleID).Str("workflow", d.WorkflowID).Str("request_id", req.ID).
		Msg("companion: a schedule was proposed and waits for approval")
	return companionJSON(map[string]any{"id": d.ScheduleID, "state": "pending_approval", "schedule": words,
		"approval_url": s.keyScheduleApprovalURL(req.ID), "expires_at": req.ExpiresAt.Format(time.RFC3339)})
}

// keyScheduleDoc checks a proposal and builds the document the person sees.
func (s *Server) keyScheduleDoc(ctx context.Context, key *persistence.APIKey, args proposeScheduleArgs, now time.Time) (brokerschedule.KeyDoc, error) {
	invalid := func(format string, a ...any) (brokerschedule.KeyDoc, error) {
		return brokerschedule.KeyDoc{}, fmt.Errorf("SCHEDULE_INVALID: "+format, a...)
	}
	d := brokerschedule.KeyDoc{Kind: persistence.ApprovalKindBrokerSchedule, ScheduleID: persistence.GenerateID(keyScheduleIDPrefix),
		APIKeyID: key.ID, KeyName: key.Name, ProjectID: key.ProjectID, WorkflowID: strings.TrimSpace(args.Workflow),
		Cron: strings.Join(strings.Fields(args.Cron), " "), Timezone: strings.TrimSpace(args.Timezone), Inputs: bytes.TrimSpace(args.Inputs)}
	if d.Timezone == "" {
		d.Timezone = "UTC"
	}
	if len(d.Inputs) == 0 || string(d.Inputs) == "null" {
		d.Inputs = json.RawMessage(`{}`)
	}
	if len(d.Inputs) > keyScheduleMaxInputBytes {
		return invalid("inputs are over %d bytes", keyScheduleMaxInputBytes)
	}
	if args.Until != "" {
		until, err := time.Parse(time.RFC3339, strings.TrimSpace(args.Until))
		if err != nil || !until.After(now) {
			return invalid("until must be an RFC 3339 time in the future")
		}
		until = until.UTC()
		d.Until = &until
	}
	if n := args.Notify; n != nil {
		if n.Token != "" || n.Credential != "" {
			return invalid("notify takes a url only; a schedule's push carries no token or credential")
		}
		if s.companionPushConfigs == nil {
			return invalid("this daemon does not push, so a schedule cannot name a notify url")
		}
		d.NotifyURL = strings.TrimSpace(n.URL)
		if len(d.NotifyURL) > keyScheduleMaxNotifyURLSize {
			return invalid("notify.url is over %d bytes", keyScheduleMaxNotifyURLSize)
		}
		if err := companionpush.ValidateNotifyURL(d.NotifyURL, s.companionPushAllowed(key.ProjectID)); err != nil {
			return invalid("%s", err.Error())
		}
	}
	run, err := s.checkKeySchedule(ctx, key, d)
	if err != nil {
		return brokerschedule.KeyDoc{}, fmt.Errorf("SCHEDULE_REFUSED: %w", err)
	}
	sched, err := d.Schedule()
	if err != nil {
		return invalid("%s", err.Error())
	}
	if err := run.wf.Broker.CheckSchedule(sched); err != nil {
		return invalid("%s", strings.TrimPrefix(err.Error(), "broker.schedule."))
	}
	// The inputs are stored and run for as long as the schedule lives.
	if why := s.egress.scanAgentDoc(egressscan.SurfaceAPIArgs, key.ProjectID, "propose_schedule", d.Inputs); why != "" {
		return invalid("the inputs look like they hold a credential: %s", why)
	}
	if id := strings.TrimSpace(args.Replaces); id != "" {
		what, err := s.replacedSchedule(ctx, key, id)
		if err != nil {
			return brokerschedule.KeyDoc{}, err
		}
		d.Replaces, d.ReplacesText = id, what
	}
	return d, nil
}

// replacedSchedule says in words what the key's active schedule id is.
func (s *Server) replacedSchedule(ctx context.Context, key *persistence.APIKey, id string) (string, error) {
	row, err := s.ownKeySchedule(ctx, key, id)
	if err != nil {
		return "", err
	}
	if row.State != persistence.BrokerKeyScheduleActive {
		return "", fmt.Errorf("SCHEDULE_INVALID: schedule %s is not active, so it cannot be replaced", id)
	}
	d, err := brokerschedule.ParseKeyDoc(row.Doc, row.DocSHA256)
	if err != nil {
		return "", err
	}
	sched, err := d.Schedule()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%q, %s", d.WorkflowID, agentadmin.DescribeSchedule(sched)), nil
}

// ownKeySchedule is one of key's schedules; another key's reads as absent.
func (s *Server) ownKeySchedule(ctx context.Context, key *persistence.APIKey, id string) (*persistence.BrokerKeySchedule, error) {
	row, err := s.keySchedules.Repo.Get(ctx, id)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		return nil, fmt.Errorf("read schedule: %w", err)
	}
	if err != nil || row.APIKeyID != key.ID {
		return nil, fmt.Errorf("SCHEDULE_NOT_FOUND: this key has no schedule %q", id)
	}
	return row, nil
}

func (s *Server) keyScheduleApprovalURL(requestID string) string {
	return strings.TrimRight(s.keySchedules.Origin, "/") + "/ui/approve/" + requestID
}

// withdrawKeySchedule ends a waiting request. A failure is logged: the request
// then expires, and approving it applies nothing.
func (s *Server) withdrawKeySchedule(ctx context.Context, requestID, why string) {
	if _, err := s.keySchedules.Approvals.Withdraw(ctx, requestID, "broker-key-schedule", why); err != nil {
		s.logger.Warn().Err(err).Str("request_id", requestID).Msg("companion: a schedule's approval request could not be withdrawn; it will expire")
	}
}

func (s *Server) companionToolRemoveSchedule(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	var args removeScheduleArgs
	if err := decodeToolArgs("remove_schedule", raw, &args); err != nil {
		return "", err
	}
	if !s.keySchedules.on() {
		return "", errSchedulesOff
	}
	row, err := s.ownKeySchedule(ctx, key, strings.TrimSpace(args.ID))
	if err != nil {
		return "", err
	}
	stopped, err := s.keySchedules.Repo.Stop(ctx, row.ID, "key:"+key.ID, time.Now().UTC())
	if err != nil {
		return "", fmt.Errorf("remove_schedule: %w", err)
	}
	if row.State == persistence.BrokerKeySchedulePending {
		s.withdrawKeySchedule(ctx, row.RequestID, "the assistant withdrew this schedule")
	}
	return companionJSON(map[string]any{"id": row.ID, "state": persistence.BrokerKeyScheduleStopped, "stopped": stopped})
}

// keyScheduleView is one entry of list_schedules.
type keyScheduleView struct {
	ID          string           `json:"id"`
	State       string           `json:"state"`
	Reason      string           `json:"reason,omitempty"`
	Workflow    string           `json:"workflow"`
	Schedule    string           `json:"schedule"`
	Cron        string           `json:"cron"`
	Timezone    string           `json:"timezone"`
	Inputs      json.RawMessage  `json:"inputs"`
	Until       *time.Time       `json:"until,omitempty"`
	NotifyHost  string           `json:"notify_host,omitempty"`
	Replaces    string           `json:"replaces,omitempty"`
	ApprovalURL string           `json:"approval_url,omitempty"`
	NextRun     *time.Time       `json:"next_run,omitempty"`
	LastRun     *keyScheduleLast `json:"last_run,omitempty"`
}

type keyScheduleLast struct {
	TaskID  string    `json:"task_id"`
	Status  string    `json:"status"`
	Created time.Time `json:"created"`
}

func (s *Server) companionToolListSchedules(ctx context.Context, key *persistence.APIKey, raw json.RawMessage) (string, error) {
	if err := decodeToolArgs("list_schedules", raw, &noArgs{}); err != nil {
		return "", err
	}
	if !s.keySchedules.on() {
		return "", errSchedulesOff
	}
	rows, err := s.keySchedules.Repo.ListByKey(ctx, key.ID, keyScheduleListed)
	if err != nil {
		return "", fmt.Errorf("list_schedules: %w", err)
	}
	now := time.Now().UTC()
	views := make([]keyScheduleView, 0, len(rows))
	for i := range rows {
		v, err := s.keyScheduleView(ctx, &rows[i], now)
		if err != nil {
			return "", fmt.Errorf("list_schedules: %w", err)
		}
		views = append(views, v)
	}
	return companionJSON(map[string]any{"schedules": views})
}

func (s *Server) keyScheduleView(ctx context.Context, row *persistence.BrokerKeySchedule, now time.Time) (keyScheduleView, error) {
	v := keyScheduleView{ID: row.ID, State: row.State, Workflow: row.WorkflowID}
	d, err := brokerschedule.ParseKeyDoc(row.Doc, row.DocSHA256)
	if err != nil {
		v.State, v.Reason = "blocked", err.Error()
		return v, nil
	}
	v.Cron, v.Timezone, v.Inputs, v.Until, v.Replaces = d.Cron, d.Timezone, d.Inputs, d.Until, d.Replaces
	if sched, err := d.Schedule(); err == nil {
		v.Schedule = agentadmin.DescribeSchedule(sched)
	}
	if d.NotifyURL != "" {
		v.NotifyHost = urlhost.Of(d.NotifyURL)
	}
	switch row.State {
	case persistence.BrokerKeySchedulePending:
		return v, s.pendingKeyScheduleState(ctx, row, &v, now)
	case persistence.BrokerKeyScheduleStopped:
		v.Reason = keyScheduleStopReason(row.StoppedBy)
		if row.StoppedBy == brokerschedule.StoppedByEnd {
			v.State = "ended"
		}
	case persistence.BrokerKeyScheduleActive:
		err := s.CheckKeySchedule(ctx, row)
		switch {
		case d.Until != nil && !d.Until.After(now):
			v.State = "ended"
		case errors.Is(err, brokerschedule.ErrBlocked), errors.Is(err, brokerschedule.ErrInputs):
			v.State, v.Reason = "blocked", err.Error()
		case err != nil:
			return v, err
		default:
			v.NextRun = NextKeyScheduleRun(d, now)
		}
	}
	return v, s.lastKeyScheduleRun(ctx, row, &v)
}

// pendingKeyScheduleState reads a waiting schedule's state from its request.
func (s *Server) pendingKeyScheduleState(ctx context.Context, row *persistence.BrokerKeySchedule, v *keyScheduleView, now time.Time) error {
	r, err := s.keySchedules.Approvals.Request(ctx, row.RequestID)
	switch {
	case errors.Is(err, persistence.ErrNotFound):
		v.State = persistence.ApprovalExpired
	case err != nil:
		return err
	case r.Status == persistence.ApprovalPending && !now.Before(r.ExpiresAt):
		v.State = persistence.ApprovalExpired
	case r.Status == persistence.ApprovalApproved && r.ApplyError != "":
		v.State, v.Reason = "failed", r.ApplyError
	case r.Status == persistence.ApprovalPending, r.Status == persistence.ApprovalApproved:
		// Approved and not applied yet lasts until the effect ran.
		v.State, v.ApprovalURL = "pending_approval", s.keyScheduleApprovalURL(r.ID)
	default:
		v.State = r.Status
	}
	return nil
}

// keyScheduleStopReason says who stopped a schedule.
func keyScheduleStopReason(by string) string {
	who, id, _ := strings.Cut(by, ":")
	switch who {
	case "device":
		return "the user stopped it on their phone"
	case "replaced":
		return "replaced by " + id
	case brokerschedule.StoppedByEnd:
		return "its end passed"
	}
	return "removed with remove_schedule"
}

// lastKeyScheduleRun reads the newest task of the schedule.
func (s *Server) lastKeyScheduleRun(ctx context.Context, row *persistence.BrokerKeySchedule, v *keyScheduleView) error {
	if s.taskRepo == nil {
		return nil
	}
	source := persistence.TaskCreationSourceScheduled
	tasks, err := s.taskRepo.List(ctx, persistence.TaskFilter{ProjectID: &row.ProjectID, TaskType: &row.ID, CreationSource: &source, PageSize: 1})
	if err != nil {
		return err
	}
	if len(tasks) > 0 && tasks[0] != nil {
		v.LastRun = &keyScheduleLast{TaskID: tasks[0].ID, Status: string(tasks[0].Status), Created: tasks[0].CreatedAt.UTC()}
	}
	return nil
}

// NextKeyScheduleRun is the schedule's next slot after now, nil when it has
// none before its end.
func NextKeyScheduleRun(d brokerschedule.KeyDoc, now time.Time) *time.Time {
	loc, err := time.LoadLocation(d.Timezone)
	if err != nil {
		return nil
	}
	next, err := cronexpr.NextFireAtIn(d.Cron, now, loc)
	if err != nil || next.IsZero() || (d.Until != nil && next.After(*d.Until)) {
		return nil
	}
	return &next
}

func companionJSON(v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	return string(b), err
}
