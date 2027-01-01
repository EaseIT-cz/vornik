package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/controlplane"
	"vornik.io/vornik/internal/mcp"
	"vornik.io/vornik/internal/persistence"
)

// Control-plane console (EE UI surface — LLD 2026-07-08-control-plane-web-
// console-design). Browse the proposal ledger and approve/reject/apply/
// rollback in the browser. It reuses the SAME proposalStore + proposalApplier
// the CLI/REST use (server-side), so every daemon-side gate (self-approval,
// APPROVED-only apply, daemon-ack, busy-refuse, atomic-write + auto-rollback)
// is inherited unchanged — the UI can't bypass them. All user-derived content
// renders as escaped text (html/template auto-escaping); the success flash
// comes from a fixed message set (done=<token>), while action_error carries
// the round-tripped failure reason as escaped free text (same pattern as the
// candidate/workflow-proposal detail pages).

// adminCPInboxLimit bounds the workflow proposals and healing candidates read
// for the unified inbox. The ledger itself is paged in the query (#1504).
const adminCPInboxLimit = 500

// cpProposalsPageSize bounds how many rows the Proposals tab renders per page
// (design 2026-07-23 §C.1).
const cpProposalsPageSize = 50

// cpIsClosedStatus reports whether status is hidden from the default
// (no-filter) proposals view; each remains reachable via its own status tab.
func cpIsClosedStatus(status string) bool {
	return status == persistence.ProposalStatusRejected ||
		status == persistence.ProposalStatusRolledBack ||
		status == persistence.ProposalStatusRegressed
}

// cpOpenStatuses are the statuses of the default view.
func cpOpenStatuses() []string {
	var out []string
	for _, st := range adminCPStatuses {
		if !cpIsClosedStatus(st.Key) {
			out = append(out, st.Key)
		}
	}
	return out
}

// AdminCPRow is one proposal rendered to the console table.
type AdminCPRow struct {
	ID          string
	Title       string
	Status      string
	Kind        string
	BlastRadius string
	ProjectID   string
	ProposedBy  string
	Approver    string
	AppliedBy   string
	Rationale   string
	DiffPreview string
	Evidence    string
	// Gates for the action buttons (mirror the daemon state machine).
	CanApprove bool // DRAFT, and not an observation (those cannot be approved)
	CanReject  bool // DRAFT (reject) or APPROVED (withdraw)
	// IsObservation marks an informational row. It has no approvable change, so
	// the page says so rather than leaving a lone Reject button unexplained.
	IsObservation bool
	CanApply      bool // APPROVED + has an apply target
	CanRollback   bool // APPLIED, or an architect/healing row that is regressed
	CanDismiss    bool // ledger REGRESSED: already rolled back, nothing left but to read it
	ReviewOnly    bool // APPROVED but no apply target → "action by hand"
	// RollbackSuperseded: an APPLIED proposal that is no longer the live
	// top-of-stack for its targets — a later overlapping apply overwrote it,
	// so its rollback is unavailable (the engine guard would refuse it).
	RollbackSuperseded bool
	// AutoRetired: a closed row retired by the system (Approver system:*),
	// e.g. auto-retire-stale — labelled distinctly from human rejections.
	AutoRetired bool
	IsDaemon    bool // daemon-scope → DAEMON badge + warning line
	LiveApply   bool // applies live (skips the busy gate) → no idle wait
	// NeedsAck generalises the apply-ack checkbox (design §4.5): daemon
	// AND swarm blast radii require the operator to tick it. AckLabel is
	// the scope-appropriate wording; the form field stays ackDaemon (the
	// engine is being extended to enforce swarm server-side separately).
	NeedsAck bool
	AckLabel string
	// DiagnoseHref deep-links a latency-signal row to the hub Diagnose tab
	// pre-filled with the project. Empty unless the diagnoser is wired.
	DiagnoseHref string
	// Unified-inbox extensions (Part B §5.2): architect/healing rows folded
	// in from the memetic workflow-proposal + healing-candidate stores.
	Source     string // "" = control-plane ledger row; "architect" | "healing"
	WorkflowID string
	Confidence string // formatted architect confidence, e.g. "0.82"
	DetailHref string // the row's own page; empty when it is the page shown
	Regressed  bool
	// OutcomeNote says what became of a regressed or rolled-back change, and
	// OutcomeReason is the canary guard's recorded reason (#1491).
	OutcomeNote   string
	OutcomeReason string
	CandidateID   string // healing rows: the candidate the actions target
	TrialVerdict  string // healing rows: latest trial, e.g. "passed (replay)"
	CanRunTrial   bool   // healing rows: candidate draft/trial_failed
	CanPromote    bool   // healing rows: candidate trial_passed
}

// AdminCPTab is a status filter with its live count.
type AdminCPTab struct {
	Key    string
	Label  string
	Count  int
	Active bool
}

// AdminCPSection is one top-level hub tab (Overview / Proposals / Diagnose /
// MCP). Sections are added as they ship; Href carries the ?section= link.
type AdminCPSection struct {
	Key    string
	Label  string
	Href   string
	Active bool
}

// Hub section keys.
const (
	cpSectionOverview  = "overview"
	cpSectionProposals = "proposals"
	cpSectionDiagnose  = "diagnose"
	cpSectionMCP       = "mcp"
	// cpSectionAssist is an OUTBOUND tab: it links to /ui/operator/assist
	// rather than rendering inside the hub. The assistant belongs to the
	// control plane conceptually — every run files a proposal into this very
	// ledger — but design §6.3 puts its door on the CE operator shell
	// (operatorCapable), never in the EE admin router, which answers 501
	// EDITION_UNSUPPORTED in Community. So it is linked, not absorbed.
	cpSectionAssist = "assist"
)

// AdminCPSourceCount is the open-DRAFT count for one proposal source
// (ProposedBy), shown on the Overview tab.
type AdminCPSourceCount struct {
	Source string
	Label  string
	Open   int
}

// AdminCPIncident is one open self-heal incident (a DRAFT proposed by
// self-heal), summarised for the Overview tab.
type AdminCPIncident struct {
	ID        string
	ProjectID string
	Title     string
	RootCause string
}

// cpSourceLabels maps a ProposedBy token to a human label for the Overview.
var cpSourceLabels = map[string]string{
	"operator-ui":     "Operator (UI)",
	"tune-detector":   "Tune detector",
	"instinct":        "Instinct",
	"diagnose":        "Diagnose",
	cpSourceSelfHeal:  "Self-heal",
	cpSourceArchitect: "Architect",
	cpSourceHealing:   "Healing",
}

func cpSourceLabel(src string) string {
	if l, ok := cpSourceLabels[src]; ok {
		return l
	}
	if src == "" {
		return "(unknown)"
	}
	return src
}

// AdminControlPlaneData backs admin_control_plane.html.
type AdminControlPlaneData struct {
	adminCommonData
	Available    bool
	Section      string           // active hub section
	Sections     []AdminCPSection // top-level hub tabs
	Filter       string
	SourceFilter string // ProposedBy filter (proposals section)
	// FocusProposal is a ?proposal=<id> deep link: the page shows THAT
	// proposal rather than the paginated inbox.
	//
	// The assistant console links here after filing, and the link was
	// produced without the destination implementing it — so it dropped the
	// operator into the general inbox, where their proposal might be on any
	// page and hidden by the default filter (re-audit 2026-09-15,
	// CA-13). A link whose target ignores it is not a link.
	FocusProposal string
	// FocusMissing marks a deep link whose proposal could not be found, so
	// the page says so instead of silently showing the whole inbox.
	FocusMissing bool
	Tabs         []AdminCPTab
	SourceTabs   []AdminCPTab
	Rows         []AdminCPRow
	// DiagnoseLocked marks a CE daemon (no diagnoser wired): the Diagnose
	// tab is dropped from Sections and a muted upgrade caption renders in
	// its place (design §7 CE note).
	DiagnoseLocked bool
	// Overview section.
	SourceCounts  []AdminCPSourceCount
	OpenIncidents []AdminCPIncident
	OpenTotal     int
	// Black Box open triggers folded into the Overview (item 5 part 3).
	// Empty in CE / when the healing-trigger repo is unwired.
	OpenTriggers         []HealingTriggerRow
	OpenTriggerCount     int
	TriggerGenerateWired bool // the architect is wired → show Generate candidate
	// Diagnose section.
	Diagnose *AdminCPDiagnoseResult
	// MCP section.
	MCPRows []AdminCPMCPRow
	// MCPWaiting lists the un-namespaced credentials the configuration
	// references that resolve nowhere: their servers are refused at
	// registration and so absent from MCPRows (GitHub #623).
	MCPWaiting []CredentialRow
	// MCPRefused lists the servers the daemon refused to register, with the
	// reason, daemon catalogue first (GitHub #625 item 5).
	MCPRefused  []mcp.Refusal
	MCPWritable bool
	Flash       string
	Error       string
	LoadFailed  bool // the ledger could not be read: no list, and no claim that it is empty
	// Paginator drives the shared pagination partial ("Showing 1–50 of
	// 290", GitHub #1089 proposal 3).
	Paginator Paginator
}

// AdminCPDiagnoseResult backs the Diagnose tab after a run.
type AdminCPDiagnoseResult struct {
	Focus           string
	Ran             bool
	RootCause       string
	Confidence      string
	Evidence        []string
	SuggestedChange string
	ProposalID      string
	Err             string
}

var adminCPStatuses = []struct{ Key, Label string }{
	{persistence.ProposalStatusDraft, "Pending"},
	{persistence.ProposalStatusApproved, "Approved"},
	{persistence.ProposalStatusApplied, "Applied"},
	{persistence.ProposalStatusRejected, "Rejected"},
	{persistence.ProposalStatusRolledBack, "Rolled back"},
	{persistence.ProposalStatusRegressed, "Regressed"},
}

// cpFlashMessages maps the done= redirect token to a FIXED message (never
// echo the raw param — XSS-safe).
var cpFlashMessages = map[string]string{
	"APPROVED":      "Proposal approved. If it has a change to apply, it is under Approved.",
	"REJECTED":      "Proposal rejected.",
	"applied":       "Proposal applied (config hot-reloaded).",
	"rolled-back":   "Proposal rolled back.",
	"dismissed":     "Dismissed. The change stays rolled back; you find it under Rolled back, with the reason.",
	"not-regressed": "Nothing to dismiss: this proposal is not marked as regressed any more.",
	"self-approval": "Rejected: you can't approve your own proposal.",
	"proposer-unknown": "Refused: this proposal does not say who filed it, so nobody can approve it. " +
		"Reject it and file it again.",
	"not-decidable": "This is an observation — informational only, so there is nothing to approve. " +
		"Dismiss it with Reject once you've read it.",
	"busy":         "Refused: tasks are running in scope — retry when idle.",
	"ack-required": "Refused: a daemon- or swarm-scope change needs the blast-radius acknowledgement checkbox.",
	"review-only":  "This proposal has no applyable change — action it by hand.",
	"stale-base":   "Refused: config.yaml changed since this proposal was drafted — re-draft it (nothing was written).",
	"not-approved": "Refused: only an APPROVED proposal can be applied.",
	"apply-failed": "Apply failed (auto-rolled-back if the config was rejected).",
	"timed-out":    mcpToolsTimedOutMessage,
	"content-too-large": "Refused: the file this proposal rewrites is larger than the apply size cap — " +
		"nothing was written. Raise controlplane's content cap or split the change.",
	"wall-clock-lowered": "Refused: the workflow's maxWallClock was lowered since this proposal was drafted, " +
		"so its step timeout would exceed the cap and do nothing — nothing was written. Reject it; the detector re-files if still needed.",
	"error": "That action could not be completed.",
	// MCP-tab (hub §4) write outcomes.
	"mcp-proposed":          "MCP change proposed — review the diff + apply on the Proposals tab.",
	"mcp-bad-name":          "Invalid server name (use letters, digits, - or _).",
	"mcp-use-proposed":      "Tool access proposed — review the diff of both files and apply on the Proposals tab.",
	"mcp-use-refused":       "That change could not be proposed: a tool, role or project the page did not offer, or a file that would not load.",
	"mcp-bad-transport":     "Transport must be sse or streamable-http. A stdio server is registered in the config files on the host.",
	"mcp-bad-endpoint":      "sse/streamable-http need a valid http(s) URL.",
	"mcp-stdio-refused":     "stdio MCP servers are registered by editing the config files on the host, not through the daemon: the daemon would run that program.",
	"mcp-secret":            "A field looked like a literal secret — use a ${ENV_VAR} placeholder instead.",
	"mcp-credential-name":   "To store a credential value, the reference must be secret://NAME with an UPPER_SNAKE_CASE name and no namespace.",
	"mcp-credential-failed": "The credential value could not be stored, so no proposal was filed.",
	"mcp-credential-saved":  "Credential stored, and the MCP change proposed: review the diff and apply it on the Proposals tab.",
	"mcp-not-found":         "No MCP server by that name to remove.",
	// Discovery verdicts, surfaced instead of hidden: each is our own
	// structural conclusion about the vendor, reached before any token request
	// exists, so none can carry a vendor body or a secret — and each tells the
	// operator what to do next.
	"mcp-no-discovery": "This server publishes no OAuth discovery metadata — no protected-resource " +
		"document at the challenge URL or any well-known path. Vornik cannot find its endpoints " +
		"automatically. Supply authorization_endpoint and token_endpoint on the server (and a " +
		"client_id / client_secret, since a server without discovery almost never offers dynamic " +
		"registration either).",
	"mcp-not-protected": "This server answered an unauthenticated request normally, so it needs no " +
		"OAuth grant. Set its auth mode to none.",
	"mcp-server-refused": "This server refused the connection outright, with no authentication " +
		"challenge — the shape a vendor WAF presents rather than an authorization failure. Check " +
		"the URL and whether the vendor is blocking this host.",
	// Auth-block + consent outcomes. Every token a handler can redirect with
	// needs an entry: a missing one renders a BLANK banner, which reads as
	// "nothing happened" after a Connect that actually failed.
	"mcp-bad-auth":       "Invalid authentication block — credential fields take a secret://NAME reference, and the mode must suit the transport.",
	"mcp-disconnected":   "Stored OAuth grant deleted. The server's config is untouched — reconnect needs no config change.",
	"mcp-connect-failed": "Could not start the OAuth flow — see the daemon log for the reason (it is not shown here: a vendor error body can echo the client secret).",
	// Unified-inbox round-trip tokens (Part B §5.2): the memetic workflow-
	// proposal and healing-candidate handlers redirect here on success when
	// the hub form carried return_to=control-plane.
	"wf-approved":    "Workflow proposal approved.",
	"wf-rejected":    "Workflow proposal rejected.",
	"wf-applied":     "Workflow proposal applied (WORKFLOW.md updated).",
	"wf-rolled-back": "Workflow proposal rolled back.",
	// One token per real outcome. "Trial started" covered both modes and
	// was true of neither for static, which finishes before the redirect
	// (report 2026-09-16).
	"trial-replay-started":      "Replay trial started — it runs in the background; the verdict lands on the candidate's trial history.",
	"trial-static-passed":       "Static trial PASSED — the candidate's shape and policy validate clean. This does NOT unlock promotion, and the candidate stays in draft: promotion requires a replay trial, which re-runs the recorded evidence with side-effects blocked.",
	"trial-static-failed":       "Static trial FAILED — the candidate's shape or policy did not validate. The validator's findings are on the candidate's trial history.",
	"trial-static-inconclusive": "Static trial finished without a pass or fail verdict — see the candidate's trial history.",
	"candidate-promoted":        "Candidate promoted — the repair was applied via its workflow proposal.",
	"candidate-rejected":        "Candidate rejected — production untouched.",
	// Black Box trigger actions folded into the Overview (item 5 part 3).
	"trigger-dismissed":   "Black Box trigger dismissed.",
	"candidate-generated": "Candidate generated — review it on the Proposals tab.",
}

// AdminControlPlane renders /ui/admin/control-plane (GET) and applies an
// approve/reject/apply/rollback decision (POST form).
func (s *Server) AdminControlPlane(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		s.adminCPDecide(w, r)
		return
	}
	// The MCP section's form carries a credential value field (GitHub #623):
	// the page is never cached.
	w.Header().Set("Cache-Control", "no-store")
	section := normalizeCPSection(r.URL.Query().Get("section"))
	// CE gate (design §6.3): without a diagnoser the Diagnose tab does not
	// exist — a direct ?section=diagnose falls back to the Overview and the
	// tab bar renders the EE upgrade caption instead.
	if section == cpSectionDiagnose && s.diagnoser == nil {
		section = cpSectionOverview
	}
	filter := normalizeCPFilter(r.URL.Query().Get("status"))
	data := AdminControlPlaneData{
		adminCommonData: adminCommonData{Title: "Control plane", CurrentPage: "admin-control-plane", IsAdmin: true},
		Available:       s.proposalStore != nil,
		Section:         section,
		Filter:          filter,
		Flash:           cpFlashMessages[r.URL.Query().Get("done")],
		DiagnoseLocked:  s.diagnoser == nil,
	}
	// Round-tripped failure reason from a workflow-proposal / healing-
	// candidate action (return_to=control-plane), only when signed by
	// this process, so a link cannot plant its own text.
	data.Error = s.signedNoticeKind(r, "action_error")
	data.Sections = s.cpSections(section)
	if !data.Available {
		s.render(w, "admin_control_plane.html", data)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var err error
	switch section {
	case cpSectionOverview:
		var counts []persistence.ProposalCount
		var incidents []*persistence.ControlPlaneProposal
		if counts, err = s.proposalStore.CountByStatus(ctx); err != nil {
			break
		}
		incidents, err = s.proposalStore.List(ctx, persistence.ProposalListFilter{
			Statuses: []string{persistence.ProposalStatusDraft}, ProposedBy: cpSourceSelfHeal})
		if err != nil {
			break
		}
		s.buildCPOverview(ctx, &data, counts, incidents)
	case cpSectionDiagnose:
		// GET renders the form; a ?focus= deep-link (latency-row "Diagnose ↗")
		// pre-fills it. The verdict comes from the POST handler.
		if focus := strings.TrimSpace(r.URL.Query().Get("focus")); focus != "" {
			data.Diagnose = &AdminCPDiagnoseResult{Focus: focus}
		}
	case cpSectionMCP:
		s.buildCPMCP(ctx, &data)
	default: // proposals
		data.SourceFilter = strings.TrimSpace(r.URL.Query().Get("source"))
		if focus := strings.TrimSpace(r.URL.Query().Get("proposal")); focus != "" {
			err = s.buildCPFocusedProposal(ctx, &data, focus)
			break
		}
		err = s.buildCPProposals(ctx, &data, filter, data.SourceFilter, parsePageParam(r.URL.Query()))
	}
	if err != nil {
		s.logger.Warn().Err(err).Str("section", section).Msg("control plane: proposal read failed")
		data.Error, data.LoadFailed = "failed to load proposals", true
	}
	s.render(w, "admin_control_plane.html", data)
}

// cpSections builds the top-level hub tab list, marking the active one. The
// section list is data-driven: Diagnose only exists when the diagnoser is
// wired (EE) — CE renders the upgrade caption in its place (design §6.3).
func (s *Server) cpSections(active string) []AdminCPSection {
	defs := []struct{ key, label string }{
		{cpSectionOverview, "Overview"},
		{cpSectionProposals, "Proposals"},
		{cpSectionDiagnose, "Diagnose"},
		{cpSectionMCP, "MCP servers"},
		{cpSectionAssist, "Configuration assistant"},
	}
	out := make([]AdminCPSection, 0, len(defs))
	for _, d := range defs {
		if d.key == cpSectionDiagnose && s.diagnoser == nil {
			continue
		}
		// Data-driven like Diagnose: never advertise a tab that leads to a
		// "not available" page.
		if d.key == cpSectionAssist && s.configAssist == nil {
			continue
		}
		href := "/ui/admin/control-plane?section=" + d.key
		switch d.key {
		case cpSectionAssist:
			href = "/ui/operator/assist"
		case cpSectionProposals:
			href += "&status=" + persistence.ProposalStatusDraft // what waits for a decision (GitHub #1518)
		}
		out = append(out, AdminCPSection{Key: d.key, Label: d.label, Href: href, Active: d.key == active})
	}
	return out
}

func normalizeCPSection(v string) string {
	switch strings.TrimSpace(v) {
	case cpSectionProposals, cpSectionDiagnose, cpSectionMCP:
		return v
	default:
		return cpSectionOverview
	}
}

// AdminControlPlaneDiagnose handles POST /ui/admin/control-plane/diagnose — the
// Diagnose tab's trigger form. Runs the diagnoser and re-renders the hub on the
// Diagnose section with the verdict inline (no redirect, so the result shows).
func (s *Server) AdminControlPlaneDiagnose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Redirect(w, r, "/ui/admin/control-plane?section=diagnose", http.StatusSeeOther)
		return
	}
	_ = r.ParseForm()
	focus := strings.TrimSpace(r.FormValue("focus"))
	propose := r.FormValue("propose") == "on" || r.FormValue("propose") == "true"
	data := AdminControlPlaneData{
		adminCommonData: adminCommonData{Title: "Control plane", CurrentPage: "admin-control-plane", IsAdmin: true},
		Available:       s.proposalStore != nil,
		Section:         cpSectionDiagnose,
		DiagnoseLocked:  s.diagnoser == nil,
	}
	data.Sections = s.cpSections(cpSectionDiagnose)
	res := &AdminCPDiagnoseResult{Focus: focus}
	data.Diagnose = res
	switch {
	case s.diagnoser == nil:
		res.Err = "The diagnose engine is not wired on this daemon."
	case focus == "":
		res.Err = "Enter a focus (a project id, a task id, or free text)."
	default:
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		verdict, proposalID, err := s.diagnoser.Diagnose(ctx, focus, propose)
		res.Ran = true
		if err != nil {
			res.Err = err.Error()
		} else if verdict != nil {
			res.RootCause = verdict.RootCause
			res.Confidence = verdict.Confidence
			res.Evidence = verdict.Evidence
			res.SuggestedChange = verdict.SuggestedChange
			res.ProposalID = proposalID
		}
	}
	s.render(w, "admin_control_plane.html", data)
}

// buildCPOverview fills the Overview section: open-DRAFT counts per source +
// the open self-heal incidents.
func (s *Server) buildCPOverview(ctx context.Context, data *AdminControlPlaneData, counts []persistence.ProposalCount, incidents []*persistence.ControlPlaneProposal) {
	// Black Box open triggers — pre-decision signals folded into the hub
	// Overview so an operator can dismiss them or generate a candidate
	// without leaving for /ui/admin/blackbox. EE-only surface (nil repo in
	// CE leaves the panel hidden). The action buttons POST to the existing
	// blackbox trigger endpoints with return_to=control-plane.
	if s.healingTriggerRepo != nil {
		if trigs, err := s.healingTriggerRepo.List(ctx, persistence.HealingTriggerListFilter{
			Status: persistence.HealingTriggerStatusOpen, PageSize: 20,
		}); err == nil {
			for _, t := range trigs {
				data.OpenTriggers = append(data.OpenTriggers, healingTriggerToRow(t))
			}
			data.OpenTriggerCount = len(data.OpenTriggers)
			data.TriggerGenerateWired = s.healingGenerator != nil
		}
	}

	for _, c := range counts { // ordered by source within a status
		if c.Status != persistence.ProposalStatusDraft {
			continue
		}
		data.OpenTotal += c.Count
		data.SourceCounts = append(data.SourceCounts, AdminCPSourceCount{
			Source: c.ProposedBy, Label: cpSourceLabel(c.ProposedBy), Open: c.Count,
		})
	}
	// The architect's and the healing rows wait on the same tab (GitHub #1518).
	inboxRows, _, _ := s.buildCPInboxRows(ctx)
	waiting := map[string]int{}
	for _, r := range inboxRows {
		if r.Status == persistence.ProposalStatusDraft {
			waiting[r.Source]++
		}
	}
	for _, src := range []string{cpSourceArchitect, cpSourceHealing} {
		if n := waiting[src]; n > 0 {
			data.OpenTotal += n
			data.SourceCounts = append(data.SourceCounts, AdminCPSourceCount{Source: src, Label: cpSourceLabel(src), Open: n})
		}
	}
	for _, p := range incidents {
		data.OpenIncidents = append(data.OpenIncidents, AdminCPIncident{
			ID: p.ID, ProjectID: p.ProjectID, Title: p.Title,
			RootCause: skillBodyPreview(p.Rationale, 200),
		})
	}
}

// buildCPProposals fills the Proposals section: the status tab bar + the
// filtered rows of the UNIFIED inbox — control-plane ledger rows plus the
// architect/healing rows folded in from the memetic stores (Part B §5.2).
//
// The ledger is counted and paged by the database, so every row is reachable
// however many there are (#1504). The list is the matching ledger rows followed
// by the matching inbox rows, and the page is a window over that sequence.
func (s *Server) buildCPProposals(ctx context.Context, data *AdminControlPlaneData, filter, sourceFilter string, page int) error {
	ledgerCounts, err := s.proposalStore.CountByStatus(ctx)
	if err != nil {
		return err
	}
	inboxRows, architectWired, healingWired := s.buildCPInboxRows(ctx)
	counts := map[string]int{}
	sourceCounts := map[string]int{}
	sourceOrder := []string{}
	// Default view (no status filter) hides closed ledger rows; each remains
	// reachable via its own status tab (design 2026-07-23 §C.1).
	statuses := []string{filter}
	if filter == "" {
		statuses = cpOpenStatuses()
	}
	total, ledgerMatches := len(inboxRows), 0
	for _, c := range ledgerCounts {
		counts[c.Status] += c.Count
		if _, seen := sourceCounts[c.ProposedBy]; !seen {
			sourceOrder = append(sourceOrder, c.ProposedBy)
		}
		sourceCounts[c.ProposedBy] += c.Count
		total += c.Count
		if slices.Contains(statuses, c.Status) && (sourceFilter == "" || c.ProposedBy == sourceFilter) {
			ledgerMatches += c.Count
		}
	}
	for _, r := range inboxRows {
		counts[r.Status]++
		sourceCounts[r.Source]++
	}
	// The view without a status hides closed ledger rows (REJECTED/ROLLED_BACK),
	// so its tab count must exclude them too — otherwise the badge advertises
	// rows the view doesn't render (mirrors the skills "Current" tab).
	openCount := total - counts[persistence.ProposalStatusRejected] - counts[persistence.ProposalStatusRolledBack] - counts[persistence.ProposalStatusRegressed]
	for _, st := range adminCPStatuses {
		data.Tabs = append(data.Tabs, AdminCPTab{Key: st.Key, Label: st.Label, Count: counts[st.Key], Active: filter == st.Key})
	}
	// Not "Open": it holds what waits and every applied change (GitHub #1518).
	data.Tabs = append(data.Tabs, AdminCPTab{Key: "", Label: "All current", Count: openCount, Active: filter == ""})
	// Source (ProposedBy) filter tabs — only when there's more than one
	// source to slice. The architect/healing options exist only when their
	// stores are wired (CE nil-store degradation, §6.1).
	sort.Strings(sourceOrder)
	if architectWired {
		sourceOrder = append(sourceOrder, cpSourceArchitect)
	}
	if healingWired {
		sourceOrder = append(sourceOrder, cpSourceHealing)
	}
	if len(sourceOrder) > 1 {
		data.SourceTabs = append(data.SourceTabs, AdminCPTab{Key: "", Label: "All sources", Count: total, Active: sourceFilter == ""})
		for _, src := range sourceOrder {
			data.SourceTabs = append(data.SourceTabs, AdminCPTab{Key: src, Label: cpSourceLabel(src), Count: sourceCounts[src], Active: sourceFilter == src})
		}
	}
	// Architect and healing rows are not in the ledger: selecting their source
	// hides the ledger, and selecting a ledger source hides them.
	if sourceFilter == cpSourceArchitect || sourceFilter == cpSourceHealing {
		ledgerMatches = 0
	}
	inboxRows = slices.DeleteFunc(inboxRows, func(r AdminCPRow) bool {
		return (filter != "" && r.Status != filter) || (sourceFilter != "" && r.Source != sourceFilter)
	})

	data.Paginator = cpProposalsPaginator(ledgerMatches+len(inboxRows), page, filter, sourceFilter)
	start := (data.Paginator.Page - 1) * cpProposalsPageSize
	if start < ledgerMatches {
		f := persistence.ProposalListFilter{Statuses: statuses, ProposedBy: sourceFilter, Limit: cpProposalsPageSize, Offset: start}
		if err := s.cpAddLedgerRows(ctx, data, f); err != nil {
			return err
		}
	}
	rest := inboxRows[min(max(start-ledgerMatches, 0), len(inboxRows)):]
	room := min(cpProposalsPageSize-len(data.Rows), len(rest))
	data.Rows = append(data.Rows, rest[:room]...)
	s.cpAddOutcomes(ctx, data.Rows)
	return nil
}

// cpAddLedgerRows reads one page of the ledger into data.Rows.
func (s *Server) cpAddLedgerRows(ctx context.Context, data *AdminControlPlaneData, f persistence.ProposalListFilter) error {
	list, err := s.proposalStore.List(ctx, f)
	if err != nil {
		return err
	}
	superseded, err := s.cpSuperseded(ctx, list)
	if err != nil {
		return err
	}
	for _, p := range list {
		data.Rows = append(data.Rows, s.cpLedgerRow(p, superseded))
	}
	return nil
}

// cpSuperseded says which applied proposals a later apply has overwritten. That
// takes every applied row, not the page's, so it is read only when the page
// shows an applied one.
func (s *Server) cpSuperseded(ctx context.Context, shown []*persistence.ControlPlaneProposal) (map[string]bool, error) {
	if !slices.ContainsFunc(shown, func(p *persistence.ControlPlaneProposal) bool { return p.Status == persistence.ProposalStatusApplied }) {
		return nil, nil
	}
	applied, err := s.proposalStore.List(ctx, persistence.ProposalListFilter{Statuses: []string{persistence.ProposalStatusApplied}})
	if err != nil {
		return nil, err
	}
	return cpSupersededLedgerIDs(applied), nil
}

// buildCPFocusedProposal renders ONE proposal named by ?proposal=<id>, whatever
// its status and however old it is.
func (s *Server) buildCPFocusedProposal(ctx context.Context, data *AdminControlPlaneData, id string) error {
	data.FocusProposal = id
	p, err := s.proposalStore.GetByID(ctx, id)
	if errors.Is(err, persistence.ErrNotFound) {
		data.FocusMissing = true
		return nil
	}
	if err != nil {
		return err
	}
	superseded, err := s.cpSuperseded(ctx, []*persistence.ControlPlaneProposal{p})
	if err != nil {
		return err
	}
	row := s.cpLedgerRow(p, superseded)
	row.DetailHref = "" // this is its page
	data.Rows = []AdminCPRow{row}
	s.cpAddOutcomes(ctx, data.Rows)
	return nil
}

// cpProposalsPaginator is the tab's pager; its links keep the status and source
// filters.
func cpProposalsPaginator(total, page int, filter, sourceFilter string) Paginator {
	q := url.Values{"section": {cpSectionProposals}}
	if filter != "" {
		q.Set("status", filter)
	}
	if sourceFilter != "" {
		q.Set("source", sourceFilter)
	}
	p := NewPaginator(total, page, cpProposalsPageSize, "/ui/admin/control-plane", q)
	p.Noun = "proposals"
	return p
}

// cpProposalTargets returns the rel target paths a ledger proposal writes.
func cpProposalTargets(p *persistence.ControlPlaneProposal) []string {
	if strings.TrimSpace(p.ApplyOps) != "" {
		var ops []struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal([]byte(p.ApplyOps), &ops); err == nil {
			out := make([]string, 0, len(ops))
			for _, o := range ops {
				out = append(out, o.Path)
			}
			return out
		}
	}
	if strings.TrimSpace(p.ApplyTarget) != "" {
		return []string{p.ApplyTarget}
	}
	return nil
}

// cpSupersededLedgerIDs returns the set of APPLIED ledger proposals that are NOT
// the live top-of-stack for their targets: another APPLIED proposal with an
// overlapping target set was applied at-or-after them. Ordering-only (no disk),
// matching the render-time contract of design 2026-07-23 §D.2 — its rollback
// would be refused by the apply-engine guard, so the UI hides the button.
func cpSupersededLedgerIDs(all []*persistence.ControlPlaneProposal) map[string]bool {
	applied := make([]*persistence.ControlPlaneProposal, 0)
	for _, p := range all {
		if p != nil && p.Status == persistence.ProposalStatusApplied {
			applied = append(applied, p)
		}
	}
	superseded := map[string]bool{}
	for _, p := range applied {
		pt := cpProposalTargets(p)
		if len(pt) == 0 {
			continue
		}
		for _, q := range applied {
			if q.ID == p.ID {
				continue
			}
			if !controlplane.TargetsOverlap(pt, cpProposalTargets(q)) {
				continue
			}
			if p.AppliedAt == nil || q.AppliedAt == nil {
				superseded[p.ID] = true
				break
			}
			if q.AppliedAt.After(*p.AppliedAt) || (q.AppliedAt.Equal(*p.AppliedAt) && q.ID > p.ID) {
				superseded[p.ID] = true
				break
			}
		}
	}
	return superseded
}

// cpLedgerRow renders one control-plane ledger proposal as a hub row.
func (s *Server) cpLedgerRow(p *persistence.ControlPlaneProposal, superseded map[string]bool) AdminCPRow {
	// KindApplierManaged kinds (e.g. instinct_retire) are applied by a
	// registered state-mutating KindApplier, not the file-based path — they
	// are applyable even with empty ApplyTarget/ApplyOps.
	applyable := strings.TrimSpace(p.ApplyTarget) != "" || strings.TrimSpace(p.ApplyOps) != "" ||
		persistence.KindApplierManaged(p.Kind)
	isSuperseded := p.Status == persistence.ProposalStatusApplied && superseded[p.ID]
	row := AdminCPRow{
		ID: p.ID, Title: p.Title, Status: p.Status, Kind: p.Kind, BlastRadius: p.BlastRadius,
		ProjectID: p.ProjectID, ProposedBy: p.ProposedBy, Approver: p.Approver, AppliedBy: p.AppliedBy,
		// Full diff, not a truncated preview: the row already renders it inside a
		// scrollable box (admin_control_plane.html's max-h-40 overflow-auto), and a
		// hard 600-char cut routinely landed mid-diff on a reformat-heavy config
		// change — showing only removed lines with the paired additions cut off,
		// which read as an unreviewable, scary deletion of unrelated config.
		Rationale: p.Rationale, DiffPreview: p.Diff, Evidence: p.Evidence,
		// Observations are informational: SetStatus refuses to approve them
		// (ErrProposalNotDecidable), so offering the button invites an action the
		// domain forbids — the operator clicks Approve, the row does not move, and
		// the only feedback is a generic "could not be completed". Dismissing via
		// Reject IS allowed, so that button stays.
		CanApprove: p.Status == persistence.ProposalStatusDraft &&
			!persistence.IsObservationKind(p.Kind),
		IsObservation: persistence.IsObservationKind(p.Kind),
		// Reject a DRAFT; withdraw an APPROVED-but-unappliable proposal
		// (e.g. superseded by a re-draft) — both route to REJECTED.
		CanReject:          p.Status == persistence.ProposalStatusDraft || p.Status == persistence.ProposalStatusApproved,
		CanApply:           p.Status == persistence.ProposalStatusApproved && applyable,
		CanRollback:        p.Status == persistence.ProposalStatusApplied && !isSuperseded,
		ReviewOnly:         p.Status == persistence.ProposalStatusApproved && !applyable,
		IsDaemon:           p.BlastRadius == persistence.ProposalScopeDaemon,
		LiveApply:          p.LiveApply,
		RollbackSuperseded: isSuperseded,
		AutoRetired:        p.Status == persistence.ProposalStatusRejected && p.Approver == controlplane.AutoRetireStaleActor,
		// REGRESSED = rolled back while the cost/quality canary guard watched it
		// (design 2026-07-24 §4.4): nothing to roll back, so it is dismissed.
		Regressed:  p.Status == persistence.ProposalStatusRegressed,
		CanDismiss: p.Status == persistence.ProposalStatusRegressed,
		DetailHref: cpProposalHref(p.ID),
	}
	// Blast-radius ack (design §4.5): daemon AND swarm scopes require
	// the acknowledgement checkbox before apply. Same ackDaemon field —
	// the engine enforces swarm server-side too.
	switch p.BlastRadius {
	case persistence.ProposalScopeDaemon:
		row.NeedsAck, row.AckLabel = true, "affects all projects"
	case persistence.ProposalScopeSwarm:
		row.NeedsAck, row.AckLabel = true, "affects every project using this swarm"
	}
	// Latency-signal rows deep-link into the Diagnose tab pre-filled
	// with the project — only when the diagnoser is wired (EE).
	if s.diagnoser != nil && p.ProjectID != "" && cpEvidenceHasLatencySignal(p.Evidence) {
		row.DiagnoseHref = "/ui/admin/control-plane?section=diagnose&focus=" + url.QueryEscape(p.ProjectID)
	}
	return row
}

// cpProposalHref is the address of one proposal in Control plane.
func cpProposalHref(id string) string {
	return "/ui/admin/control-plane?section=" + cpSectionProposals + "&proposal=" + url.QueryEscape(id)
}

// cpAddOutcomes tells each rolled-back or regressed ledger row when and why it
// was rolled back, from the canary guard's record. One lookup per such row on
// the page shown.
func (s *Server) cpAddOutcomes(ctx context.Context, rows []AdminCPRow) {
	for i := range rows {
		row := &rows[i]
		if row.Source != "" || (!row.Regressed && row.Status != persistence.ProposalStatusRolledBack) {
			continue
		}
		var canary *persistence.CostTuningCanary
		var err error = persistence.ErrNotFound
		if s.costCanaries != nil {
			canary, err = s.costCanaries.GetByProposalID(ctx, row.ID)
		}
		switch {
		case err == nil && canary.Status == persistence.CanaryStatusRegressed && canary.ClosedAt != nil:
			at := canary.ClosedAt.UTC().Format("2006-01-02 15:04 UTC")
			if canary.Reason == controlplane.CanaryReasonAlreadyRolledBack {
				row.OutcomeNote = "This change was rolled back while Vornik was watching its effect, by Vornik or by a person: the record does not say which. Vornik noticed it on " + at + "."
				continue
			}
			row.OutcomeNote = "This change made results worse, so Vornik rolled it back on " + at + "."
			row.OutcomeReason = canary.Reason
		case err != nil && !errors.Is(err, persistence.ErrNotFound):
			s.logger.Warn().Err(err).Str("proposal_id", row.ID).Msg("cp inbox: canary record read failed")
			row.OutcomeNote = "This change was rolled back. The record of when and why could not be read."
		case row.Regressed:
			row.OutcomeNote = "This change was rolled back. There is no record of when and why."
		}
	}
}

// normalizeCPFilter maps a request-supplied status filter onto one of the
// fixed proposal-status CONSTANTS (or "" for "all"). It returns the matched
// constant — never the raw input — so the value threaded into the decide
// redirect target cannot carry attacker-controlled text (defuses
// go/unvalidated-url-redirection: the back URL is now built entirely from
// compile-time constants). Trimming the returned value also fixes a latent
// filter mismatch when the query param arrived with surrounding whitespace.
func normalizeCPFilter(v string) string {
	switch strings.TrimSpace(v) {
	case persistence.ProposalStatusDraft:
		return persistence.ProposalStatusDraft
	case persistence.ProposalStatusApproved:
		return persistence.ProposalStatusApproved
	case persistence.ProposalStatusApplied:
		return persistence.ProposalStatusApplied
	case persistence.ProposalStatusRejected:
		return persistence.ProposalStatusRejected
	case persistence.ProposalStatusRolledBack:
		return persistence.ProposalStatusRolledBack
	case persistence.ProposalStatusRegressed:
		return persistence.ProposalStatusRegressed
	default:
		return ""
	}
}

func (s *Server) adminCPDecide(w http.ResponseWriter, r *http.Request) {
	if s.proposalStore == nil {
		http.Error(w, "proposal ledger not wired", http.StatusNotImplemented)
		return
	}
	_ = r.ParseForm()
	// Decisions happen on the Proposals tab — return there.
	back := "/ui/admin/control-plane?section=" + cpSectionProposals
	if f := normalizeCPFilter(r.FormValue("status")); f != "" {
		back += "&status=" + url.QueryEscape(f)
	}
	// An action taken on the single-proposal view returns to it (GitHub
	// #1089 proposal 3).
	if id := strings.TrimSpace(r.FormValue("proposal")); id != "" {
		back += "&proposal=" + url.QueryEscape(id)
	}
	redirect := func(done string) {
		sep := "?"
		if strings.Contains(back, "?") {
			sep = "&"
		}
		http.Redirect(w, r, back+sep+"done="+done, http.StatusSeeOther)
	}
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.applyTimeout())
	defer cancel()
	actor := adminPrincipal(r)
	if actor == "" || actor == "unknown" {
		actor = "web-admin"
	}

	switch r.FormValue("action") {
	case "approve":
		// A stored key has another name here than on REST, where it proposed.
		p, err := s.proposalStore.GetByID(ctx, id)
		if err != nil {
			redirect("error")
			return
		}
		if p.ProposedBy != "" && p.ProposedBy == api.RequestPrincipal(r.Context()) {
			redirect("self-approval")
			return
		}
		if api.ProposerUnknown(r.Context(), p.ProposedBy) {
			redirect("proposer-unknown")
			return
		}
		s.cpApproveReject(ctx, id, persistence.ProposalStatusApproved, actor, redirect)
	case "reject":
		s.cpApproveReject(ctx, id, persistence.ProposalStatusRejected, actor, redirect)
	case "apply":
		if s.proposalApplier == nil {
			redirect("error")
			return
		}
		ack := r.FormValue("ackDaemon") == "on" || r.FormValue("ackDaemon") == "true"
		redirect(cpApplyOutcome(s.proposalApplier.Apply(ctx, id, actor, ack)))
	case "rollback":
		if s.proposalApplier == nil {
			redirect("error")
			return
		}
		if err := s.proposalApplier.Rollback(ctx, id); err != nil {
			redirect("error")
			return
		}
		redirect("rolled-back")
	case "dismiss":
		redirect(s.cpDismissRegressed(ctx, r, id, actor))
	default:
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
}

// cpDismissRegressed clears a regressed badge the operator has read, and
// returns the flash token (#1491).
func (s *Server) cpDismissRegressed(ctx context.Context, r *http.Request, id, actor string) string {
	err := s.proposalStore.DismissRegressed(ctx, id)
	if errors.Is(err, persistence.ErrProposalNotRegressed) {
		return "not-regressed"
	}
	if err != nil {
		s.logger.Warn().Err(err).Str("proposal_id", id).Msg("dismissing a regressed proposal failed")
		return "error"
	}
	if s.adminAuditRepo != nil {
		if aerr := s.adminAuditRepo.Insert(ctx, &persistence.AdminAuditEntry{
			Timestamp: time.Now().UTC(),
			Principal: actor,
			Source:    "ui",
			Action:    "control-plane-proposal.dismissed",
			Target:    id,
			Before:    persistence.ProposalStatusRegressed,
			After:     persistence.ProposalStatusRolledBack,
			IP:        clientIP(r),
			UserAgent: r.UserAgent(),
		}); aerr != nil {
			s.logger.Warn().Err(aerr).Str("proposal_id", id).Msg("audit of a dismissed proposal failed")
		}
	}
	return "dismissed"
}

func (s *Server) cpApproveReject(ctx context.Context, id, status, actor string, redirect func(string)) {
	err := s.proposalStore.SetStatus(ctx, id, status, actor)
	switch {
	case err == nil:
		redirect(status)
	case errors.Is(err, persistence.ErrProposalSelfApprove):
		redirect("self-approval")
	case errors.Is(err, persistence.ErrProposalNotDecidable):
		redirect("not-decidable")
	default:
		redirect("error")
	}
}

// cpApplyOutcome maps an apply engine error to a fixed flash token.
func cpApplyOutcome(err error) string {
	switch {
	case err == nil:
		return "applied"
	case errors.Is(err, persistence.ErrProposalNotApproved):
		return "not-approved"
	case errors.Is(err, controlplane.ErrBusy):
		return "busy"
	case errors.Is(err, controlplane.ErrDaemonAckRequired):
		return "ack-required"
	case errors.Is(err, controlplane.ErrReviewOnly):
		return "review-only"
	case errors.Is(err, controlplane.ErrStaleBase):
		// Refused BEFORE any write (base hash mismatch) — nothing was rolled
		// back, so the generic "apply-failed" message would mislead.
		return "stale-base"
	case errors.Is(err, controlplane.ErrWallClockLowered):
		// Refused by the re-validation, before any write: "apply-failed" would
		// say the config was rejected and rolled back (design §12).
		return "wall-clock-lowered"
	case errors.Is(err, controlplane.ErrContentTooLarge):
		// Also refused before any write. Fell through to "apply-failed" until
		// 2026-08-05, telling the operator their config had been rejected and
		// rolled back when in fact it was never read — see the size-cap fix.
		return "content-too-large"
	case errors.Is(err, context.DeadlineExceeded):
		// The console's bound ran out (GitHub #1018): not a rejection. Apply
		// returns nil only after a clean reload and the APPLIED ledger row, so
		// the Proposals tab is the record of whether it applied.
		return "timed-out"
	default:
		// Validation/reload failures (engine auto-rolled-back).
		return "apply-failed"
	}
}

// mcpToolsTimedOutMessage is the timed-out token's text on the hub and the
// MCP tools page (GitHub #1018).
const mcpToolsTimedOutMessage = "The apply did not finish in time. Open the Proposals tab to see whether it applied, then try again if it did not."
