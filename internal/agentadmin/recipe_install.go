package agentadmin

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/integrations/dialguard"
	"vornik.io/vornik/internal/registry"
)

// The recipe verbs (agent-administered Vornik design §19.2). list_recipes is
// a read verb the service answers from ListRecipes; install_recipe renders
// one change through Render, composed by §19.11's ordered rule.
const (
	VerbListRecipes   = "list_recipes"
	VerbInstallRecipe = "install_recipe"
)

// InstallRecipeInput is install_recipe. Schedule absent means the recipe's
// schedule_default; JSON null means no schedule; an object replaces it.
type InstallRecipeInput struct {
	Recipe    string                     `json:"recipe"`
	Project   string                     `json:"project"`
	Variables map[string]json.RawMessage `json:"variables,omitempty"`
	Schedule  json.RawMessage            `json:"schedule,omitempty"`
	// Account installs the recipe as another of the user's accounts (design
	// §22.2.8): every name it renders gains the label; "" or "default" is
	// the catalogue's own install.
	Account string `json:"account,omitempty"`
}

// The classes of one needs entry against the project (§19.11).
const (
	EntryNew          = "new"
	EntryReused       = "reused"
	EntryToolsAdded   = "tools_added"
	EntryToolsRemoved = "tools_removed"
	EntryToolsMixed   = "tools_added_and_removed"
)

// entryPlan is one needs entry, substituted and classified.
type entryPlan struct {
	need    RecipeNeed
	url     string
	class   string
	added   []string
	removed []string
	authRef string
	oauth   bool
	// listed: an unauthenticated entry Vornik could list before approval.
	listed bool
	// pending: the existing approval still waits for its tools.
	pending bool
	write   []string
	// heldAgain: read tools a removed approval of this server held as
	// changing things, which this new entry approves as reads again
	// (design §6.5, amendment #481).
	heldAgain []string
}

// installPlan is everything an install renders from.
type installPlan struct {
	rec       *Recipe
	p         *ProjectState
	wid       string
	vars      map[string]string
	entries   []entryPlan
	schedule  *ScheduleInput
	installed int // the installed version, 0 when not installed
}

func (r *Renderer) installRecipe(st *State, raw json.RawMessage) (Change, error) {
	const verb = VerbInstallRecipe
	ns := st.Namespace
	in, rec, vars, why := r.resolveInstall(ns, raw)
	if why != "" {
		return refuse(verb, ns, "%s", why), nil
	}
	plan, why := r.planInstall(st, in, rec, vars)
	if why != "" {
		return refuse(verb, ns, "%s", why), nil
	}
	return r.renderInstall(st, plan)
}

// planInstall resolves the variables, substitutes them by value and
// classifies every entry; any URL difference, credential difference or
// unauthenticated tool check failure refuses the whole install (§19.11 1).
func (r *Renderer) planInstall(st *State, in InstallRecipeInput, rec *Recipe, vars map[string]string) (*installPlan, string) {
	ns := st.Namespace
	pid := agentns.ID(ns, in.Project)
	p, ok := st.Projects[pid]
	if !ok {
		return nil, fmt.Sprintf("there is no project %q; create it first", pid)
	}
	if err := checkNewSlug("project slug", in.Project); err != nil {
		return nil, fmt.Sprintf("%v; create a project with another name for new workflows", err)
	}
	if p.Loaded == nil || p.LoadedSwarm == nil {
		return nil, fmt.Sprintf("the project %q is not loaded yet; try again in a moment", pid)
	}
	wid := WorkflowID(ns, in.Project, rec.Workflow.Slug)
	if len(wid) > maxWorkflowIDLen {
		return nil, fmt.Sprintf("the workflow ID %q is %d characters; use a shorter project slug (the limit is %d)", wid, len(wid), maxWorkflowIDLen)
	}
	plan := &installPlan{rec: rec, p: p, wid: wid}
	if w, ok := st.Workflows[wid]; ok {
		name, version := InstalledRecipe(w.Loaded)
		if name != rec.Name {
			return nil, fmt.Sprintf("%s already has a workflow %q that was not installed from this recipe; remove it first, or install into another project", pid, wid)
		}
		plan.installed = version
	}
	plan.vars = vars
	sched, why := installSchedule(rec, vars, in.Schedule)
	if why != "" {
		return nil, why
	}
	// The schedule's notify meets define_workflow's checks: push on, the
	// project's reach, the credential name (GitHub #1150 B2a-F3).
	if sched != nil {
		if why := checkScheduleNotify(st, p, sched.Notify); why != "" {
			return nil, why
		}
	}
	plan.schedule = sched
	// Classify each need against the project plus the install's earlier new
	// entries, so the per-project checks that read the project's servers (C2
	// oauthSlotTaken, the name lookup) see them too (GitHub #316; kept by
	// #402, code review 7142). The two-connections rule is no longer one of
	// them: the install's sentence says it (recipeSameAccount, which reads
	// plan.p, the project as loaded).
	planningProject := *p
	planningProject.Servers = append([]ServerState(nil), p.Servers...)
	planningProject.APIs = append([]APIState(nil), p.APIs...)
	for _, n := range rec.Needs {
		e, why := classifyEntry(st, &planningProject, n, substitute(n.URL, vars), rec.account)
		if why != "" {
			return nil, why
		}
		plan.entries = append(plan.entries, e)
		if e.class == EntryNew {
			planningProject.Servers = append(planningProject.Servers, ServerState{
				Name: e.need.Name, URL: e.url, AuthRef: e.authRef, OAuth: e.oauth,
				Account: agentns.AccountOf(rec.account),
			})
		}
	}
	// The push's credential is none of the recipe's own either (GitHub #1705).
	if sched != nil && sched.Notify != nil {
		if why := pushCredentialTaken(&planningProject, ns, strings.TrimSpace(sched.Notify.Credential)); why != "" {
			return nil, why
		}
	}
	return plan, ""
}

// resolveInstall is the part of an install that needs no state: strict
// decoding, the recipe, the project slug and the variables. The render and
// the pre-approval listing both start from it.
func (r *Renderer) resolveInstall(ns string, raw json.RawMessage) (InstallRecipeInput, *Recipe, map[string]string, string) {
	var in InstallRecipeInput
	if err := decodeStrict(raw, &in); err != nil {
		return in, nil, nil, err.Error()
	}
	in.Project = projectSlug(ns, in.Project)
	rec := r.cat.Get(in.Recipe)
	if rec == nil {
		return in, nil, nil, fmt.Sprintf("there is no recipe %q (list_recipes lists them: %s)", in.Recipe, strings.Join(r.recipeNames(), ", "))
	}
	if err := checkSlug("project", in.Project); err != nil {
		return in, nil, nil, err.Error()
	}
	vars, why := resolveVariables(rec, in.Variables)
	if why != "" {
		return in, nil, nil, why
	}
	if in.Account != "" && in.Account != agentns.DefaultAccount {
		if !agentns.ValidAccountLabel(in.Account) {
			return in, nil, nil, "the account label must be a-z, 0-9 or dashes, start with a letter and be at most 32 characters"
		}
		var err error
		if rec, err = rec.forAccount(r.cat.Envelope, in.Account); err != nil {
			return in, nil, nil, err.Error()
		}
	}
	return in, rec, vars, ""
}

// resolveVariables validates the agent's values against their types and
// fills defaults; a value is never echoed in a refusal.
func resolveVariables(rec *Recipe, in map[string]json.RawMessage) (map[string]string, string) {
	out := map[string]string{}
	for name, raw := range in {
		v, ok := rec.Variables[name]
		if !ok {
			return nil, fmt.Sprintf("the recipe %s has no variable %q (it has: %s)", rec.Name, name, strings.Join(rec.sortedVariableNames(), ", "))
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Sprintf("the variable %s must be a string", name)
		}
		if why := checkVariableValue(name, v, s); why != "" {
			return nil, why
		}
		out[name] = s
	}
	for _, name := range rec.sortedVariableNames() {
		if _, ok := out[name]; ok {
			continue
		}
		v := rec.Variables[name]
		if v.Default == nil {
			return nil, fmt.Sprintf("the variable %s is required: %s", name, v.Help)
		}
		out[name] = *v.Default
	}
	return out, ""
}

// substitute returns a value with a whole-value variable reference replaced
// by the variable's value: a typed scalar placed into the parsed structure,
// never text spliced into a document (§19.7 F7).
func substitute(value string, vars map[string]string) string {
	if m := varRefRe.FindStringSubmatch(value); m != nil {
		return vars[m[1]]
	}
	return value
}

// installSchedule is the schedule an install renders: the agent's, none
// (JSON null), or the recipe's schedule_default with its variables placed.
func installSchedule(rec *Recipe, vars map[string]string, raw json.RawMessage) (*ScheduleInput, string) {
	trimmed := strings.TrimSpace(string(raw))
	switch {
	case trimmed == "null":
		return nil, ""
	case trimmed != "":
		var s ScheduleInput
		if err := decodeStrict(raw, &s); err != nil {
			return nil, "schedule: " + err.Error()
		}
		return &s, ""
	case rec.ScheduleDefault == nil:
		return nil, ""
	}
	d := rec.ScheduleDefault
	inputs := map[string]any{}
	for k, v := range d.Inputs {
		if s, ok := v.(string); ok {
			inputs[k] = substitute(s, vars)
			continue
		}
		inputs[k] = v
	}
	rawInputs, err := json.Marshal(inputs)
	if err != nil {
		return nil, "the recipe's schedule inputs are not JSON"
	}
	return &ScheduleInput{Cron: substitute(d.Cron, vars), Timezone: substitute(d.Timezone, vars), Inputs: rawInputs}, ""
}

// classifyEntry decides one entry against the project's integration of the
// same name (§19.8 F1, §19.9 F2, §19.10 F4).
func classifyEntry(st *State, p *ProjectState, n RecipeNeed, url, account string) (entryPlan, string) {
	e := entryPlan{need: n, url: url}
	if n.Credential != nil {
		switch n.Credential.Kind {
		case CredentialOAuth:
			e.oauth = true
		default:
			e.authRef = "secret://" + st.Namespace + "/" + n.Credential.Name
		}
	}
	for _, a := range p.APIs {
		if a.Name == n.Name {
			return e, fmt.Sprintf("%s already has an API named %q; a recipe needs a server of that name. Remove it first, or install into another project", p.ID, n.Name)
		}
	}
	if why, _ := credentialOwner(st, e.authRef, account); why != "" {
		return e, why // C1 (design §22.2.3): a credential belongs to one account
	}
	var existing *ServerState
	for i := range p.Servers {
		if p.Servers[i].Name == n.Name {
			existing = &p.Servers[i]
		}
	}
	read := dedupSorted(n.ReadTools)
	if existing == nil {
		// C2 (design §22.2.3; security scan 2026-10-09, incident 1): a new
		// OAuth server never shares a sign-in slot with another server.
		if e.oauth {
			if why := oauthSlotTaken(p, n.Name); why != "" {
				return e, why
			}
		}
		e.class = EntryNew
		if prev, ok := st.Approvals[p.ID][n.Name]; ok && prev.Removed {
			e.heldAgain = intersect(read, prev.Suspended)
		}
		// The two-connections rule does not refuse a recipe entry: another
		// connection at its host under its label is said in the sentence
		// (recipeSameAccount; design §22.2.17, GitHub #402).
		if n.Credential == nil {
			if advertised, ok := st.Advertised[url]; ok && len(advertised) > 0 {
				// The unauthenticated tool check, before any approval.
				if missing := minus(read, advertised); len(missing) > 0 {
					return e, fmt.Sprintf("the server at %s does not offer %s; this recipe needs %s", url, strings.Join(missing, ", "), joinWords(read))
				}
				// GitHub #405 (design §6.4 item 6): the listing's verdict
				// decides; a recipe never approves a write as a read.
				if changes := minus(read, st.AdvertisedReads[url]); len(changes) > 0 {
					return e, uncertainWhy(url, changes)
				}
				e.listed = true
			}
		}
		return e, ""
	}
	return classifyReused(st, p, n, e, existing, read, account)
}

// classifyReused decides an entry whose server already exists in the
// project: same URL, same credential, same account, a live approval.
func classifyReused(st *State, p *ProjectState, n RecipeNeed, e entryPlan, existing *ServerState, read []string, account string) (entryPlan, string) {
	if existing.URL != e.url {
		return e, fmt.Sprintf("%s already has a server named %q at %s; remove it first, or install into another project", p.ID, n.Name, existing.URL)
	}
	if existing.AuthRef != e.authRef || existing.OAuth != e.oauth {
		return e, fmt.Sprintf("%s already has a server named %q at %s with another credential; remove it first, or install into another project", p.ID, n.Name, existing.URL)
	}
	// A reused server must act as the install's account (design §22.2.8;
	// security scan 2026-10-09, incident 1): an OAuth server has no
	// credential name for C1 to compare, so the label is compared here, and
	// the account the device approves is the one that is bound.
	if got := agentns.AccountOf(existing.Account); got != agentns.AccountOf(account) {
		return e, fmt.Sprintf("%s already has a server named %q that acts as your %s account; remove it first, or install into another project", p.ID, n.Name, got)
	}
	a, ok := st.Approvals[p.ID][n.Name]
	if !ok || !a.Live() {
		return e, fmt.Sprintf("the server %q of %s is not approved; remove it first, or install into another project", n.Name, p.ID)
	}
	e.write = a.Write
	if a.ReadPending {
		e.class, e.pending = EntryReused, true
		return e, ""
	}
	e.added, e.removed = minus(read, a.Read), minus(dedupSorted(a.Read), read)
	// GitHub #405 (design §6.4 item 6, review 923e): when the reused server
	// was listed, an added read the listing calls mutating is refused, as
	// at a new install.
	if reads, listed := st.AdvertisedReads[e.url]; listed {
		if changes := minus(e.added, reads); len(changes) > 0 {
			return e, uncertainWhy(e.url, changes)
		}
	}
	switch {
	case len(e.added) > 0 && len(e.removed) > 0:
		e.class = EntryToolsMixed
	case len(e.added) > 0:
		e.class = EntryToolsAdded
	case len(e.removed) > 0:
		e.class = EntryToolsRemoved
	default:
		e.class = EntryReused
	}
	return e, ""
}

// minus is a − b, sorted.
func minus(a, b []string) []string {
	var out []string
	for _, x := range dedupSorted(a) {
		if !contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

// renderedInstall is an install's three files and the loaded workflow.
type renderedInstall struct {
	projectYAML, swarmMD, workflowMD, swarmID string
	wf                                        *registry.Workflow
	sig                                       ReachSignature
}

// renderInstall renders the one change and composes its class (§19.11 2-4).
func (r *Renderer) renderInstall(st *State, plan *installPlan) (Change, error) {
	const verb = VerbInstallRecipe
	ns, p := st.Namespace, plan.p
	next := nextProject(plan)
	roles, dropped, why := nextRoles(plan.rec, p, plan.installed > 0, installedWorkflowsOf(st, p.ID, plan.rec.Name))
	if why != "" {
		return refuse(verb, ns, "%s", why), nil
	}
	if why := droppedRoleSwitch(st, p, roles); why != "" {
		return refuse(verb, ns, "%s", why), nil
	}
	if why := toolsStillHeld(plan, roles); why != "" {
		return refuse(verb, ns, "%s", why), nil
	}
	if why := droppedRoleInUse(st, p.ID, plan.wid, dropped); why != "" {
		return refuse(verb, ns, "%s", why), nil
	}
	next.Swarm = SwarmState{ID: p.Swarm.ID, Roles: roles}
	if next.Swarm.ID == "" {
		next.Swarm.ID = p.ID
	}
	out, why, err := r.renderInstallFiles(st, plan, next)
	if err != nil || why != "" {
		if why != "" {
			return refuse(verb, ns, "%s", why), nil
		}
		return Change{}, err
	}
	return composeInstall(st, plan, out), nil
}

// renderInstallFiles renders the project, swarm and workflow, re-parses
// them with the registry's parsers and computes the workflow's reach from
// those, as the executor will (§7.6).
func (r *Renderer) renderInstallFiles(st *State, plan *installPlan, next *ProjectState) (*renderedInstall, string, error) {
	ns, rec := st.Namespace, plan.rec
	out := &renderedInstall{swarmID: next.Swarm.ID}
	var err error
	if out.projectYAML, err = r.renderProject(st, next); err != nil {
		return nil, "", err
	}
	if out.swarmMD, err = r.renderSwarm(st, next); err != nil {
		return nil, "", err
	}
	loadedSwarm, err := registry.ParseSwarmMarkdown([]byte(out.swarmMD), swarmPath(next.Swarm.ID))
	if err != nil {
		return nil, "", fmt.Errorf("rendered swarm does not parse: %w", err)
	}
	var loadedProject registry.Project
	if err := yaml.Unmarshal([]byte(out.projectYAML), &loadedProject); err != nil {
		return nil, "", fmt.Errorf("rendered project does not parse: %w", err)
	}
	schedule, why := renderSchedule(plan.schedule, ns)
	if why != "" {
		return nil, why, nil
	}
	data := workflowData{
		Namespace: ns, ID: plan.wid, DisplayName: rec.Workflow.Slug, Description: rec.Workflow.Purpose,
		Entrypoint: rec.Workflow.Steps[0].Name, InputSchema: rec.inputSchema, EgressSchema: rec.egressJSON,
		MaxBytes: egressDocBytes, Steps: recipeSteps(rec), Schedule: schedule, Version: recipeVersionTag(rec.Name, rec.Version),
	}
	if why := droppedStepSwitch(st, plan.wid, data.Steps); why != "" {
		return nil, why, nil
	}
	if out.workflowMD, err = r.renderWorkflow(st, data); err != nil {
		return nil, "", err
	}
	if out.wf, why = parseRenderedWorkflow(out.workflowMD, plan.wid); why != "" {
		return nil, why, nil
	}
	if out.sig, err = SignatureOf(&loadedProject, loadedSwarm, out.wf); err != nil {
		return nil, "", err
	}
	return out, "", nil
}

// composeInstall applies §19.11's ordered rule to a rendered install: one
// approval when an entry is new or adds tools, or the workflow's reach
// changed (removals ride with it); else a narrowing applied at once; else
// inert, with nothing to file when no file differs.
func composeInstall(st *State, plan *installPlan, out *renderedInstall) Change {
	ns, rec, p, wid := st.Namespace, plan.rec, plan.p, plan.wid
	hash := out.sig.Hash()
	prev := st.Workflows[wid]
	reachChanged := prev == nil || prev.ApprovedReach != hash
	c := Change{ReadSet: map[string]string{}, Class: Inert, reach: &out.sig, recipe: rec}
	c.Locks = []string{lockProject(p.ID), lockWorkflow(wid), projectPath(p.ID), swarmPath(out.swarmID), workflowPath(wid)}
	for _, f := range []struct{ path, content string }{
		{projectPath(p.ID), out.projectYAML}, {swarmPath(out.swarmID), out.swarmMD}, {workflowPath(wid), out.workflowMD},
	} {
		expect(st, c.ReadSet, f.path)
		if h, ok := st.FileHashes[f.path]; ok && h == HashContent([]byte(f.content)) {
			continue // identical: nothing to write
		}
		c.Ops = append(c.Ops, opFor(st, f.path, f.content))
	}
	widening := reachChanged
	for _, e := range plan.entries {
		c.Locks = append(c.Locks, lockIntegration(p.ID, e.need.Name))
		switch e.class {
		case EntryNew, EntryToolsAdded, EntryToolsMixed:
			widening = true
			g := entryGrant(p.ID, e)
			if e.class == EntryNew { // a new destination records its grant (§6.12, #403)
				g.PrivateReach = privateReach(dialguard.PrivateHostsFor(p.ID, st.PrivateHosts), e.url)
			}
			if rec.account != "" {
				g.Account = &AccountGrant{Label: rec.account}
				if c.accounts == nil {
					c.accounts = map[string]string{}
				}
				c.accounts[g.Name] = accountWords(rec.account, "", "", true)
			}
			c.Grant.Integrations = append(c.Grant.Integrations, g)
		}
		if len(e.removed) > 0 {
			c.Narrow.RemovedTools = append(c.Narrow.RemovedTools, ToolRemoval{Project: p.ID, Name: e.need.Name, Tools: e.removed, Kind: NarrowingRecipeTools})
		}
	}
	switch {
	case widening:
		c.Class = Widening
		if reachChanged {
			c.Grant.Workflows = map[string]string{wid: hash}
		}
		c.Credentials = credentialFollowUps(rec, p.ID)
		same, phrases := recipeSameAccount(st, plan)
		for name, phrase := range phrases {
			if c.accounts == nil {
				c.accounts = map[string]string{}
			}
			c.accounts[name] = phrase
		}
		var newURLs []string // a new server's host is named if it is an intranet host (§6.10, #403)
		for _, e := range plan.entries {
			if e.class == EntryNew {
				newURLs = append(newURLs, e.url)
			}
		}
		c.Sentence = installSentence(ns, rec, p.ID, plan, wid, out.wf, prev) + intranetSentence(dialguard.PrivateHostsFor(p.ID, st.PrivateHosts), newURLs...) + recipeSharedCredentials(st, plan) + same
		c.CallerText = scheduleInputs(out.wf.Broker.Schedule)
	case len(c.Narrow.RemovedTools) > 0:
		c.Sentence = fmt.Sprintf("Your assistant (%s) updated %q in %s to version %d; %s.", ns, rec.Title, p.ID, rec.Version, removalPhrase(plan))
	case len(c.Ops) == 0:
		c.Sentence = fmt.Sprintf("%q is already installed in %s at version %d with these settings; nothing changed.", rec.Title, p.ID, rec.Version)
		c.Locks = nil
	default:
		c.Sentence = fmt.Sprintf("Your assistant (%s) updated %q in %s to version %d; what it can reach and what it returns are unchanged.", ns, rec.Title, p.ID, rec.Version)
	}
	return c
}

// entryGrant is what approving an entry records: its read set becomes
// exactly the recipe's read_tools. A server Vornik could not list without
// its credential stays read-pending, and its tools are approved after the
// credential is stored (§19.8 F6, the tools-approval check).
func entryGrant(pid string, e entryPlan) IntegrationGrant {
	g := IntegrationGrant{Project: pid, Name: e.need.Name, Kind: "mcp", URL: e.url, Write: e.write}
	if e.class == EntryNew && !e.listed {
		g.ReadPending = true
		return g
	}
	g.Read = dedupSorted(e.need.ReadTools)
	return g
}

// nextProject is the project with the recipe's servers and secrets.
func nextProject(plan *installPlan) *ProjectState {
	p := plan.p
	next := *p
	next.Servers = append([]ServerState(nil), p.Servers...)
	next.Secrets = append([]string(nil), p.Secrets...)
	for _, e := range plan.entries {
		tools := dedupSorted(e.need.ReadTools)
		switch e.class {
		case EntryNew:
			next.Servers = append(next.Servers, ServerState{Name: e.need.Name, URL: e.url, AuthRef: e.authRef, OAuth: e.oauth, Tools: tools, Account: plan.rec.account})
		case EntryToolsAdded, EntryToolsRemoved, EntryToolsMixed:
			for i := range next.Servers {
				if next.Servers[i].Name == e.need.Name {
					next.Servers[i].Tools = tools
				}
			}
		}
		if e.authRef != "" {
			if ref := strings.TrimPrefix(e.authRef, "secret://"); !contains(next.Secrets, ref) {
				next.Secrets = append(next.Secrets, ref)
			}
		}
	}
	return &next
}

// nextRoles is the swarm's roles with the recipe's, each named
// <recipe>-<role> (§19.7 F4). An installed recipe's own roles are replaced;
// any other role of the same full name is refused, so nothing is applied
// (§19.8 test 5). It also returns the names of roles the install drops.
func nextRoles(rec *Recipe, p *ProjectState, installed bool, installs []string) ([]RoleSpec, []string, string) {
	mine := map[string]bool{}
	for _, role := range rec.Team {
		mine[rec.RoleName(role.Name)] = true
	}
	var out []RoleSpec
	var dropped []string
	for _, role := range p.Swarm.Roles {
		ours := installed && ownsRole(rec, installs, role.Name)
		if ours {
			if !mine[role.Name] {
				dropped = append(dropped, role.Name)
			}
			continue
		}
		if mine[role.Name] {
			return nil, nil, fmt.Sprintf("%s already has a role named %q; rename or remove it first, or install into another project", p.ID, role.Name)
		}
		if role.Instructions == "" {
			// A role with no text at all; since §18.11 the read-back carries
			// each role's instructions, so this is no longer the common case.
			role.Instructions = role.Description
		}
		out = append(out, role)
	}
	for _, role := range rec.Team {
		tools := dedupSorted(append(append([]string(nil), role.Tools...), "file_write"))
		out = append(out, RoleSpec{Name: rec.RoleName(role.Name), Description: firstLine(role.Instructions),
			Instructions: strings.TrimSpace(role.Instructions), Tools: tools})
	}
	if len(out) > 0 && !hasRole(out, defaultRole().Name) {
		out = append(out, defaultRole())
	}
	return out, dropped, ""
}

func hasRole(roles []RoleSpec, name string) bool {
	for _, r := range roles {
		if r.Name == name {
			return true
		}
	}
	return false
}

// toolsStillHeld refuses removing a read tool another role still holds: its
// workflows would be refused at execution.
func toolsStillHeld(plan *installPlan, roles []RoleSpec) string {
	for _, e := range plan.entries {
		for _, t := range e.removed {
			full := "mcp__" + e.need.Name + "__" + t
			for _, role := range roles {
				if ownsRole(plan.rec, nil, role.Name) {
					continue
				}
				if contains(role.Tools, full) {
					return fmt.Sprintf("this version no longer uses %s of %q, but the role %q still holds it; change that role first", t, e.need.Name, role.Name)
				}
			}
		}
	}
	return ""
}

// droppedRoleInUse refuses dropping a role another workflow still runs.
func droppedRoleInUse(st *State, project, own string, dropped []string) string {
	for _, wid := range st.workflowsOf(project) {
		w := st.Workflows[wid]
		if wid == own || w.Loaded == nil {
			continue
		}
		for name, step := range w.Loaded.Steps {
			if contains(dropped, step.Role) {
				return fmt.Sprintf("workflow %s step %s uses the role %q, which this version removes", wid, name, step.Role)
			}
		}
	}
	return ""
}

// recipeSteps links the recipe's steps in order, the last to done, with the
// hand-off text of design §18.10.
func recipeSteps(rec *Recipe) []stepData {
	steps := rec.Workflow.Steps
	out := make([]stepData, 0, len(steps))
	for i, s := range steps {
		next := "done"
		if i+1 < len(steps) {
			next = steps[i+1].Name
		}
		closing := closingOneStep
		if len(steps) > 1 {
			closing = closingMultiStep
		}
		last := i+1 == len(steps)
		requireOutputGlob := ""
		if !last {
			requireOutputGlob = "artifacts/out/" + s.Name + ".md"
		}
		out = append(out, stepData{Name: s.Name, Role: rec.RoleName(s.Role), Instructions: strings.TrimSpace(s.Instructions), Next: next,
			RequireOutputGlob: requireOutputGlob, First: i == 0, Last: last, Closing: closing})
	}
	return out
}

// credentialFollowUps is one request per distinct credential (§19.9 F1,
// §19.11 F5): entries naming the same credential share it.
func credentialFollowUps(rec *Recipe, pid string) []CredentialFollowUp {
	reads := map[string][]string{}
	kinds := map[string]string{}
	var names []string
	for _, n := range rec.Needs {
		if n.Credential == nil {
			continue
		}
		if _, ok := kinds[n.Credential.Name]; !ok {
			names = append(names, n.Credential.Name)
		}
		kinds[n.Credential.Name] = n.Credential.Kind
		reads[n.Credential.Name] = append(reads[n.Credential.Name], n.Reads)
	}
	sort.Strings(names)
	out := make([]CredentialFollowUp, 0, len(names))
	for _, name := range names {
		out = append(out, CredentialFollowUp{Project: pid, Name: name, Kind: kinds[name],
			Purpose: fmt.Sprintf("Read %s for the %s recipe", joinWords(reads[name]), rec.Title)})
	}
	return out
}

// installSentence is the approval sentence: the catalogue's fixed title and
// plain line, and only daemon-computed reach slots (the project, each
// server's name, URL and tools, the schedule): no variable or agent text
// reaches it otherwise (§19.7 F3, §19.8).
func installSentence(ns string, rec *Recipe, pid string, plan *installPlan, wid string, wf *registry.Workflow, prev *WorkflowState) string {
	var b strings.Builder
	if plan.installed > 0 {
		fmt.Fprintf(&b, "Your assistant (%s) wants to upgrade %q in %s from version %d to version %d", ns, rec.Title, pid, plan.installed, rec.Version)
	} else {
		fmt.Fprintf(&b, "Your assistant (%s) wants to install %q (version %d) in %s", ns, rec.Title, rec.Version, pid)
	}
	if rec.account != "" {
		b.WriteString(" for " + accountWords(rec.account, "", "", true))
	}
	var reads []string
	for _, e := range plan.entries {
		s := fmt.Sprintf("%s through the server %q at %s", e.need.Reads, e.need.Name, e.url)
		switch e.class {
		case EntryNew:
			s += fmt.Sprintf(" (it works with a server that offers %s)", joinWords(dedupSorted(e.need.ReadTools)))
			if len(e.heldAgain) > 0 {
				s += fmt.Sprintf(" (Vornik had stopped %s on that server because it could not tell that they only read; this lets them run as reads again)", joinWords(e.heldAgain))
			}
		case EntryToolsAdded:
			s += fmt.Sprintf(", now also with %s", joinWords(e.added))
		case EntryToolsMixed:
			s += fmt.Sprintf(", now also with %s and no longer with %s", joinWords(e.added), joinWords(e.removed))
		case EntryToolsRemoved:
			s += fmt.Sprintf(", no longer with %s", joinWords(e.removed))
		}
		reads = append(reads, s)
	}
	fmt.Fprintf(&b, ": it reads %s, and returns %s.", joinWords(reads), rec.Returns)
	b.WriteString(scheduleSentence(wid, wf.Broker.Schedule, prev))
	var creds []string
	for _, f := range credentialFollowUps(rec, pid) {
		creds = append(creds, f.Name)
	}
	if len(creds) > 0 {
		fmt.Fprintf(&b, " It uses the credential %s; you enter any that is not set yet on your phone after you approve.", joinWords(creds))
	}
	return b.String()
}

// removalPhrase names the tools a narrowing drops.
func removalPhrase(plan *installPlan) string {
	var parts []string
	for _, e := range plan.entries {
		if len(e.removed) > 0 {
			parts = append(parts, fmt.Sprintf("it no longer uses %s of %q", joinWords(e.removed), e.need.Name))
		}
	}
	return strings.Join(parts, "; ")
}

func (r *Renderer) recipeNames() []string {
	var out []string
	for _, rec := range r.cat.Recipes {
		out = append(out, rec.Name)
	}
	return out
}

// RecipeListTargets returns the URLs of an install's entries that declare no
// credential: the only servers Vornik may list before an approval (the
// unauthenticated tool check, §19.8 F6). Nil when the input does not
// resolve; the render then refuses it with the reason. project is the
// install's full project ID, whose intranet grant the listing dials with
// (part 06 §6.12, GitHub #403).
func (r *Renderer) RecipeListTargets(ns string, input json.RawMessage) (project string, urls []string) {
	// One resolution with the install (review 20261003-e379 F6): an input
	// the install would refuse is never listed.
	in, rec, vars, why := r.resolveInstall(ns, input)
	if why != "" {
		return "", nil
	}
	for _, n := range rec.Needs {
		if n.Credential == nil {
			urls = append(urls, substitute(n.URL, vars))
		}
	}
	return agentns.ID(ns, in.Project), urls
}

// RecipeView is one recipe as list_recipes shows it (§19.2, §19.8 F2).
type RecipeView struct {
	Name            string               `json:"name"`
	Version         int                  `json:"version"`
	Title           string               `json:"title"`
	Summary         string               `json:"summary"`
	EnvelopeVersion int                  `json:"envelope_version"`
	Variables       []RecipeVariableView `json:"variables"`
	Needs           []RecipeNeedView     `json:"needs"`
	LinkHosts       []string             `json:"link_hosts"`
	Returns         RecipeReturns        `json:"returns"`
	ScheduleDefault *RecipeSchedule      `json:"schedule_default,omitempty"`
	// Sentence is the approval sentence of a fresh install, with the
	// daemon-filled slots shown as <placeholders>.
	Sentence  string          `json:"sentence"`
	Installed []RecipeInstall `json:"installed"`
	// Accounts says the recipe may be installed once per account (design
	// §22.2.8).
	Accounts string `json:"accounts"`
	// Connector says the user can install the recipe themselves from their
	// paired device's Connectors page (design §19.14.8 item 6).
	Connector bool `json:"connector"`
}

// RecipeVariableView is one variable.
type RecipeVariableView struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Help     string   `json:"help,omitempty"`
	Values   []string `json:"values,omitempty"`
	Default  *string  `json:"default,omitempty"`
	Required bool     `json:"required"`
}

// RecipeNeedView is one needs entry.
type RecipeNeedView struct {
	Name       string            `json:"name"`
	Reads      string            `json:"reads"`
	URL        string            `json:"url"`
	ReadTools  []string          `json:"read_tools"`
	Credential *RecipeCredential `json:"credential,omitempty"`
	WorksWith  string            `json:"works_with"`
}

// RecipeReturns is what a recipe returns: its plain line, the egress fields
// in words, and the envelope fields every recipe carries.
type RecipeReturns struct {
	Plain    string   `json:"plain"`
	Fields   []string `json:"fields"`
	Envelope []string `json:"envelope"`
}

// RecipeInstall is one installation in the namespace.
type RecipeInstall struct {
	Project  string `json:"project"`
	Workflow string `json:"workflow"`
	Version  int    `json:"version"`
	// Account is the label of an install as another account; omitted for
	// the catalogue's own install.
	Account string `json:"account,omitempty"`
}

// ListRecipes is list_recipes for the namespace in st.
func (r *Renderer) ListRecipes(st *State) []RecipeView {
	out := []RecipeView{}
	for _, rec := range r.cat.Recipes {
		v := RecipeView{Name: rec.Name, Version: rec.Version, Title: rec.Title, Summary: rec.Summary,
			EnvelopeVersion: rec.EnvelopeVersion, LinkHosts: append([]string{}, rec.LinkHosts...),
			Variables: []RecipeVariableView{}, Needs: []RecipeNeedView{}, Installed: []RecipeInstall{},
			ScheduleDefault: rec.ScheduleDefault,
			Returns: RecipeReturns{Plain: rec.Returns, Fields: rec.egressLines,
				Envelope: []string{"status", "errors", "empty", "as_of", "items[].source", "items[].id", "items[].link"}}}
		if len(rec.LinkHosts) == 0 {
			v.Returns.Envelope = v.Returns.Envelope[:len(v.Returns.Envelope)-1]
		}
		for _, name := range rec.sortedVariableNames() {
			vr := rec.Variables[name]
			v.Variables = append(v.Variables, RecipeVariableView{Name: name, Type: vr.Type, Help: vr.Help, Values: vr.Values, Default: vr.Default, Required: vr.Default == nil})
		}
		placeholders := map[string]string{}
		for name := range rec.Variables {
			placeholders[name] = "<" + name + ">"
		}
		plan := &installPlan{rec: rec}
		for _, n := range rec.Needs {
			v.Needs = append(v.Needs, RecipeNeedView{Name: n.Name, Reads: n.Reads, URL: n.URL, ReadTools: dedupSorted(n.ReadTools),
				Credential: n.Credential, WorksWith: "works with a server that offers " + joinWords(dedupSorted(n.ReadTools))})
			plan.entries = append(plan.entries, entryPlan{need: n, url: substitute(n.URL, placeholders), class: EntryNew})
		}
		v.Sentence = installSentenceTemplate(st.Namespace, rec, plan)
		v.Accounts = RecipeAccountsRule
		v.Connector = rec.IsConnector()
		for _, id := range sortedWorkflowKeys(st) {
			w := st.Workflows[id]
			if name, version := InstalledRecipe(w.Loaded); name == rec.Name {
				v.Installed = append(v.Installed, RecipeInstall{Project: w.Project, Workflow: id, Version: version,
					Account: accountOfInstall(rec, w.Project, id)})
			}
		}
		out = append(out, v)
	}
	return out
}

// installSentenceTemplate is a fresh install's sentence with placeholders.
func installSentenceTemplate(ns string, rec *Recipe, plan *installPlan) string {
	wf := &registry.Workflow{Broker: &registry.WorkflowBroker{}}
	if d := rec.ScheduleDefault; d != nil {
		placeholders := map[string]string{}
		for name := range rec.Variables {
			placeholders[name] = "<" + name + ">"
		}
		inputs := map[string]any{}
		for k, v := range d.Inputs {
			if s, ok := v.(string); ok {
				v = substitute(s, placeholders)
			}
			inputs[k] = v
		}
		wf.Broker.Schedule = &registry.BrokerSchedule{Cron: substitute(d.Cron, placeholders), Timezone: substitute(d.Timezone, placeholders), Inputs: inputs}
	}
	return installSentence(ns, rec, "<project>", plan, "<workflow>", wf, nil)
}

func sortedWorkflowKeys(st *State) []string {
	out := make([]string, 0, len(st.Workflows))
	for id := range st.Workflows {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// recipeSameAccount is the two-connections rule for an install (design
// §22.2.17, GitHub #402): a recipe entry is not refused for sharing a host
// with another connection under its label and another credential; the
// sentence says the two are one account, and how to decline. It fires
// exactly where sameAccountAtHost would have refused: a new entry with a
// credential, against the project's connections and the install's other
// new entries. connectionsOf skips write siblings, so none is said twice.
// It returns the sentence and the plain view's account phrase per entry it
// names. Every name in it is daemon-computed (§19.7 F3).
func recipeSameAccount(st *State, plan *installPlan) (string, map[string]string) {
	label := agentns.AccountOf(plan.rec.account)
	phrase := accountWords(label, "", "", true)
	hosts, news := newEntriesByHost(plan, label)
	var b strings.Builder
	phrases := map[string]string{}
	for _, h := range hosts {
		s, said := sameAccountAt(st, plan.p, h, news[h], phrase)
		b.WriteString(s)
		for _, n := range said {
			phrases[n] = phrase
		}
	}
	return b.String(), phrases
}

// newEntriesByHost groups an install's new credentialed entries by host,
// hosts in entry order.
func newEntriesByHost(plan *installPlan, label string) ([]string, map[string][]connection) {
	var hosts []string
	news := map[string][]connection{}
	for _, e := range plan.entries {
		c := connection{project: plan.p.ID, name: e.need.Name, url: e.url, authRef: e.authRef, oauth: e.oauth, label: label}
		if e.class != EntryNew || c.credentialKey() == "" {
			continue
		}
		h := hostKey(e.url)
		if _, ok := news[h]; !ok {
			hosts = append(hosts, h)
		}
		news[h] = append(news[h], c)
	}
	return hosts, news
}

// sameAccountAt is recipeSameAccount's sentence for one host h and the
// install's new entries there, with the entries it names ("" and none when
// there is nothing to say).
func sameAccountAt(st *State, p *ProjectState, h string, news []connection, phrase string) (string, []string) {
	seen := map[string]bool{}
	var joined []connection
	var joining []string
	for _, n := range news {
		others := sameAccountAtHost(p, n)
		if len(others) > 0 {
			joining = append(joining, n.name) // an entry sharing the existing credential is C4's, not this
		}
		for _, c := range others {
			if !seen[c.name] {
				seen[c.name] = true
				joined = append(joined, c)
			}
		}
	}
	if len(joined) > 0 {
		return joiningSentence(st, p, h, joining, joined), joining
	}
	keys := map[string]bool{}
	var all []string
	for _, n := range news {
		keys[n.credentialKey()] = true
		all = append(all, n.name)
	}
	if len(keys) < 2 {
		return "", nil
	}
	own := ", each with its own credential"
	if len(keys) < len(news) {
		own = fmt.Sprintf(", with %d credentials among them", len(keys)) // two entries share a key (C4)
	}
	return fmt.Sprintf(" %s reach %s as one account, %s%s. If they are not one account, decline this.", joinWords(all), h, phrase, own), all
}

// joiningSentence says that the new entries joining at h act as the
// account the existing connections there already act as, each named by its
// own account words (its provider identity when it has one).
func joiningSentence(st *State, p *ProjectState, h string, joining []string, joined []connection) string {
	var as []string
	for _, c := range joined {
		a := st.Approvals[p.ID][c.name]
		as = append(as, c.name+" already reaches as "+accountWords(c.label, a.AccountIdentity, a.IdentitySource, true))
	}
	const decline = " If that is another account, decline this and have your assistant install it with another account label."
	if len(joining) == 1 {
		return fmt.Sprintf(" %s reaches %s, which %s: it will act as that same account, with its own credential.", joining[0], h, joinWords(as)) + decline
	}
	return fmt.Sprintf(" %s reach %s, which %s: they will act as that same account, each with its own credential.", joinWords(joining), h, joinWords(as)) + decline
}

// recipeSharedCredentials is C4 for an install (design §22.2.3; security
// scan 2026-10-09, incident 2): a credential another connection of the
// namespace already names is said, with each connection that shares it, so
// a person never approves, unknowingly, a server acting with a key entered
// for another project. A server the install reuses is not "another".
func recipeSharedCredentials(st *State, plan *installPlan) string {
	var out strings.Builder
	seen := map[string]bool{}
	for _, e := range plan.entries {
		if e.authRef == "" || seen[e.authRef] {
			continue
		}
		seen[e.authRef] = true
		_, sharers := credentialOwner(st, e.authRef, plan.rec.account)
		var others []connection
		for _, c := range sharers {
			if c.project == plan.p.ID && c.name == e.need.Name {
				continue
			}
			others = append(others, c)
		}
		out.WriteString(sharedCredentialSentence(strings.TrimPrefix(e.authRef, "secret://"+st.Namespace+"/"), others))
	}
	return out.String()
}
