package agentadmin

import (
	"net/netip"
	"sort"

	"vornik.io/vornik/internal/integrations/dialguard"
	"vornik.io/vornik/internal/registry"
)

// SubscriptionTarget is where an event subscription sends, and the
// credential reference ("secret://<ns>/<name>") of its bearer, or "".
type SubscriptionTarget struct{ URL, TokenFrom string }

// State is the namespace's current, approved state, read by the caller from
// the live registry, the config tree and the approval tables. Every map is
// keyed by full ID ("<ns>--<slug>").
type State struct {
	Namespace string
	// DefaultBudgetUSD is a new project's monthly cap; CeilingUSD the
	// namespace's approved ceiling (the configured default until a device
	// approves a raise).
	DefaultBudgetUSD float64
	CeilingUSD       float64
	// PendingAddsUSD is the sum of AddsUSD of the namespace's OTHER waiting
	// requests that add spending (project creations and budget raises; never
	// a device enrolment or a credential slot): the conditional figure of a
	// ceiling sentence (design §18.4 item 3). A snapshot, not the guarantee.
	PendingAddsUSD float64
	// AgentImage is the runtime image agent roles run in.
	AgentImage string
	// The admin verbs' caps (agent_admin.max_concurrent_tasks,
	// max_role_tokens, max_role_tool_iterations; part 06 §6.9). Zero
	// refuses every value, so a State built without them sets nothing.
	MaxConcurrentTasksCap    int
	MaxRoleTokensCap         int
	MaxRoleToolIterationsCap int
	// AgentMaxTokens is the agent LLM's max_tokens and ModelMaxTokens its
	// model_limits: a role's tokens in force when it sets none (0 is the
	// provider's own default, which Vornik cannot see).
	AgentMaxTokens int
	ModelMaxTokens map[string]int
	// WritesOn is the daemon's broker.writes: proposals need it (P4.8).
	WritesOn bool
	// PushOn is whether the daemon pushes companion events (capability
	// companion-push): a schedule's notify needs it (#1114 part 3).
	PushOn bool
	// PrivateHosts is agent_admin.private_api_hosts, parsed: the operator's
	// list of intranet hosts an approved agent server or API may reach on a
	// private address (part 06 §6.7, §6.8), for every project; scope it with
	// dialguard.PrivateHostsFor. Read to say so in an approval sentence
	// (§6.10), to record the grant and to check it at apply (§6.12, GitHub
	// #403); the dial guard reads the list itself.
	PrivateHosts []dialguard.PrivateHost

	Projects  map[string]*ProjectState
	Workflows map[string]*WorkflowState
	// FileHashes maps a configs-relative path of this namespace's files to
	// its current sha256 (hex). A path absent from it does not exist.
	FileHashes map[string]string
	// Sources holds the bytes of the same files, from the same read as
	// FileHashes. Metadata edits patch a project's bytes; a render keeps the
	// operator's switches found in them (keptLines).
	Sources map[string][]byte
	// SubscriptionTargets are the targets of the namespace's event
	// subscription, live and awaiting approval: a credential one names is in
	// use (GitHub #1154).
	SubscriptionTargets []SubscriptionTarget
	// Locked holds every path and entity ID a pending change holds.
	Locked map[string]bool
	// LockedBy names, per lock, the waiting request that holds it ("<id>
	// (<kind>)"), so a refusal can say which approval to wait for (design
	// §18.2). Optional: a lock without an entry is refused without a name.
	LockedBy map[string]string
	// Approvals maps project ID → integration name → its approval.
	Approvals map[string]map[string]IntegrationApproval
	// Advertised maps an MCP server URL to the tools it advertised when the
	// caller listed them for this verb call; absent means "could not list".
	Advertised map[string][]string
	// AdvertisedReads maps the same URL to the subset of its advertised
	// tools Vornik's classifier (mcp.Tool.IsMutating, judged by the service
	// on the full descriptor) calls read-only (design §6.4, GitHub #405).
	// FAIL CLOSED: an advertised tool absent from it is treated as one that
	// changes things and is never approved as a read. Filled only by the
	// service from its own listing, never from verb input.
	AdvertisedReads map[string][]string
	// ListFailed maps a server URL to the class of its failed pre-approval
	// listing ("connection refused", "HTTP 401", ...), so the approval
	// sentence says why no tools were listed (design §6.1, review 03b6).
	ListFailed map[string]string
	// models is the operator's model catalogue (agent_admin.models), each
	// entry classified against the live router when the state was read
	// (design §18.6 item 2). Empty: no model is offered. It is set only by
	// UseModelCatalogue, so it is always BuildCatalogue's output (review
	// 20261003-a525 A3; a source test pins it).
	models map[string]CatalogueModel
	// ApprovedDestinations holds the namespace's live (not removed) model
	// destination approvals, "<sub-provider>@<endpoint host>".
	ApprovedDestinations map[string]bool
	// CredentialSet holds the namespace's credential NAMEs that have a stored
	// value (status only, never a value), so a credential sentence can say
	// that it replaces one (design §22.2.3 C5).
	CredentialSet map[string]bool
}

// ProjectState is one agent project as loaded.
type ProjectState struct {
	ID          string
	DisplayName string
	Purpose     string
	MonthlyUSD  float64
	// MaxConcurrentTasks is the project's maxConcurrentTasks as loaded; 0
	// is no per-project limit (part 06 §6.9, GitHub #798).
	MaxConcurrentTasks int
	// PushAllowed is companion_push.allowed_cidrs as loaded: the private
	// ranges a push from this project may reach (#1114 part 3).
	PushAllowed []netip.Prefix
	// SharedMemory is memory.shared_with_namespace as loaded (part 24
	// §24.6), so a verb that re-renders the project keeps it.
	SharedMemory      bool
	DefaultWorkflowID string
	Home              bool
	Swarm             SwarmState
	Servers           []ServerState
	APIs              []APIState
	Secrets           []string
	// Loaded and LoadedSwarm are the registry objects, for reach signatures.
	Loaded      *registry.Project
	LoadedSwarm *registry.Swarm
}

// SwarmState is a project's swarm (one per project, same slug).
type SwarmState struct {
	ID    string
	Roles []RoleSpec
}

// RoleSpec is one role.
type RoleSpec struct {
	Name         string
	Description  string
	Instructions string
	Tools        []string
	// Model is the role's model from the catalogue; "" runs the operator's
	// global agent model (design §18.6 item 2).
	Model string
	// MaxTokens and MaxToolIterations are the role's limits; 0 is the
	// installation default (part 06 §6.9, GitHub #805).
	MaxTokens         int
	MaxToolIterations int
}

// ServerState is one project-scoped MCP server as rendered.
type ServerState struct {
	Name    string
	URL     string
	AuthRef string // "secret://<ns>/<NAME>" or ""
	// OAuth marks auth mode oauth; Scopes are what the grant asks for.
	OAuth  bool
	Scopes []string
	Write  bool
	Tools  []string
	// Transport is the server's MCP transport; "" means streamable-http
	// (design §6.1, 2026-10-08).
	Transport string
	// Account is the connection's account label; "" is the default (design
	// §22.2.1). A write sibling carries its base's.
	Account string
}

// WorkflowState is one agent workflow as loaded.
type WorkflowState struct {
	ID      string
	Project string
	// ApprovedReach is the approved reach-signature hash, or "" when none
	// was ever approved.
	ApprovedReach string
	// Loaded is the registry object, for reach signatures.
	Loaded *registry.Workflow
}

// IntegrationApproval is one row of agent_integration_approvals.
type IntegrationApproval struct {
	Kind        string
	URL         string
	Read        []string
	Write       []string
	ReadPending bool
	Removed     bool
	// Suspended are the read tools the daemon held as changing things on
	// this approval (design §6.5, amendment #481); a re-add's sentence
	// names those it would approve as reads again.
	Suspended []string
	// The connection's identity and where it came from (design §22.2.2);
	// the label is the project file's.
	AccountIdentity, IdentitySource string
}

// Live reports whether the approval is in force.
func (a IntegrationApproval) Live() bool { return !a.Removed }

// budgetTotal sums the namespace's project caps.
func (s *State) budgetTotal() float64 {
	t := 0.0
	for _, p := range s.Projects {
		t += p.MonthlyUSD
	}
	return t
}

// workflowsOf returns the IDs of a project's workflows, sorted.
func (s *State) workflowsOf(project string) []string {
	var out []string
	for id := range s.Workflows {
		if ProjectOfWorkflow(id) == project {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// UseModelCatalogue classifies the operator's catalogue (BuildCatalogue) into
// the state and returns the entries not offered. The one way a State gets
// its models.
func (s *State) UseModelCatalogue(specs []ModelSpec, resolve ModelResolver, price ModelPricer) []CatalogueFinding {
	cat, findings := BuildCatalogue(specs, resolve, price)
	s.models = cat
	return findings
}
