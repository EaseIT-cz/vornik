// Package runtime provides Podman container lifecycle management for vornik.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/agentuser"
	"vornik.io/vornik/internal/projectdeps"
	"vornik.io/vornik/internal/spawn"
)

// maxPodmanArgs is a hard ceiling on the pre-allocated capacity of a
// podman argv slice. The real arg count is a small multiple of the
// container's env-var and mount counts (well under 100 in practice),
// but those counts are influenced by task-submitted config, so the
// capacity hint is clamped to keep an attacker-inflated config from
// driving an unbounded pre-allocation (CodeQL go/uncontrolled-allocation-size).
// append still grows the slice past this bound for any legitimate size.
const maxPodmanArgs = 4096

// synthesisedUserLogMsg is R7's log line, emitted once per image id.
const synthesisedUserLogMsg = "agent --user synthesised from the daemon uid (D5)"

// PodmanNotAvailableError is returned when podman is not found or not running.
type PodmanNotAvailableError struct {
	Err error
}

func (e *PodmanNotAvailableError) Error() string {
	return fmt.Sprintf("podman not available: %v", e.Err)
}

func (e *PodmanNotAvailableError) Unwrap() error {
	return e.Err
}

// ContainerNotFoundError is returned when a container is not found.
type ContainerNotFoundError struct {
	ContainerID string
}

func (e *ContainerNotFoundError) Error() string {
	return fmt.Sprintf("container not found: %s", e.ContainerID)
}

// Manager controls local Podman agent runtimes.
// It is stateless - all state is derived from Podman via labels - except
// synthLogged, a log-once set (D5 R7) whose loss only repeats a log line, and
// stopping, which ends with the process.
type Manager struct {
	podmanPath string

	// defaultTimeout bounds every podman verb except run, pull and wait
	// (outcome-quality LLD §S7 #8). Applied by podman(), the choke point.
	defaultTimeout time.Duration

	// imageTimeout bounds run and pull, which may transfer an image
	// (outcome-quality LLD §S7 #8). Zero means defaultImageTimeout.
	imageTimeout time.Duration

	// execPodman runs one podman argv on the already-bounded context. nil
	// means the spawn path (spawnPodman). A test seam: it lets a test read the
	// deadline each verb gets without a real podman.
	execPodman func(ctx context.Context, args []string) ([]byte, error)

	// userNSMode is the configured Podman user namespace mode.
	userNSMode string

	// allowHostUserns controls whether fallback to --userns=host is permitted.
	allowHostUserns bool

	// agentMemoryLimit is the default --memory applied to every agent
	// container that does not carry its own.
	//
	// THE DEFAULT LIVES HERE, not at the ContainerConfig construction sites,
	// and that placement is the guard. Two of the three sites build bare
	// ContainerConfig literals, so "every site sets the field" is an
	// aspiration no test can assert — and a fourth site would have been one
	// literal away from running unbounded, which is the defect this whole
	// change exists to close. With the default at the single point the field
	// reaches podman, forgetting is harmless: unbounded now requires the
	// explicit `agent_memory_limit: "none"`.
	//
	// "none" (or "unbounded"), NOT the empty string. An ABSENT key and
	// `agent_memory_limit: ""` decode identically in YAML, so empty is the
	// DERIVE path and cannot also be the escape hatch. An earlier version of
	// this comment said `""` unbounds, which would have sent an operator
	// reaching for the escape under pressure to a still-bounded daemon
	// (review-20260921-bfb8 F1).
	//
	// 0 here means no limit, reachable only from that explicit setting or
	// from a host whose total memory could not be read.
	agentMemoryLimit int64

	// runAsUser is the value passed to podman --user for every container it
	// starts. Empty means trust the image's USER directive. A typical value
	// is "1000:1000" to guarantee non-root even if an image regresses.
	runAsUser string

	// readOnlyRoot and pidsLimit harden every agent container (GitHub #569;
	// 08-runtime-manager-podman.md, "Change 2026-10-28"). Off and 0 emit
	// nothing, so the run argv is the one before #569.
	readOnlyRoot bool
	pidsLimit    int

	// sweepWarned holds the containers the orphan sweep kept and warned
	// about, so each is warned about once per process (orphan_sweep.go).
	sweepMu     sync.Mutex
	sweepWarned map[string]bool

	// daemonUID, daemonGID and rootless are the daemon's own identity, which
	// the D5 resolver (internal/agentuser) needs: with run_as_user empty, a
	// rootless keep-id attempt of a uid-agnostic image runs as daemonUID:GID
	// (onboarding-hardening-design.md, D5 R3). New() records them from the
	// process; a zero Manager is rootful, so it never synthesises a --user.
	daemonUID int
	daemonGID int
	rootless  bool

	// stopping is set when the service begins to stop (BeginShutdown).
	stopping atomic.Bool

	// imageLabelFunc reads an image's id and whether it carries the
	// uid-agnostic label. Nil uses readImageUIDAgnostic (one `podman image
	// inspect`). A seam so tests need no podman.
	imageLabelFunc func(ctx context.Context, image string) (imageID string, uidAgnostic bool, err error)

	// imagePullFunc pulls the pinned agent image when its label could not be
	// read because it is not local yet (D5 residual 2, GitHub #161). Nil uses
	// pullAgentImage (`podman pull --quiet`, spawn-law Correction
	// 2026-10-12). A seam so tests need no registry.
	imagePullFunc func(ctx context.Context, image string) error
	// versionProbe replaces the `podman version --format json` exec in
	// verifyPodmanAvailable. Nil (the daemon) execs podman. A seam so unit
	// tests that build a Manager never shell out to the host's podman (#127;
	// runtime LLD, amendment 2026-10-12). Its result is judged exactly as the
	// exec's is (podmanVersionUsable).
	versionProbe func(ctx context.Context) ([]byte, error)

	// synthLogged holds the image ids whose synthesised --user has been
	// logged (R7: once per image id). The one piece of in-memory state the
	// Manager keeps; losing it on restart only repeats a log line.
	synthMu     sync.Mutex
	synthLogged map[string]bool

	// daemonSocketPath is the host-side path to the daemon's unix
	// socket (server.unix_socket). When set, NetworkDaemonOnly
	// containers bind-mount it at DaemonOnlySocketContainerPath and
	// reach the daemon over it with no network device. Empty means
	// daemon-only roles still run --network=none but lose daemon
	// access (fail closed) — a loud misconfiguration, logged at start.
	daemonSocketPath string

	// defaultNetwork is the network policy applied to roles that don't
	// set ContainerConfig.Network explicitly (runtime.default_network).
	// Empty = the historical permissive default (no --network flag).
	// Set to NetworkDaemonOnly to make zero-egress the default for all
	// roles, with network:egress as the per-role opt-out.
	defaultNetwork NetworkMode

	// metrics holds the Prometheus metrics for the runtime.
	metrics *Metrics

	logger zerolog.Logger
}

// ManagerOption is a functional option for configuring the Manager.
type ManagerOption func(*Manager)

// WithPodmanPath sets a custom path to the podman binary.
func WithPodmanPath(path string) ManagerOption {
	return func(m *Manager) {
		m.podmanPath = path
	}
}

// WithVersionProbe replaces the podman availability probe's exec with fn. It
// receives the probe's bounded context (versionProbeTimeout) and returns what
// `podman version --format json` would have: output and error, judged by
// podmanVersionUsable. For tests; the daemon never sets it.
func WithVersionProbe(fn func(ctx context.Context) ([]byte, error)) ManagerOption {
	return func(m *Manager) {
		m.versionProbe = fn
	}
}

// WithDefaultTimeout sets the bound on every podman verb except run, pull
// and wait (default 60s; outcome-quality LLD §S7 #8).
func WithDefaultTimeout(d time.Duration) ManagerOption {
	return func(m *Manager) {
		m.defaultTimeout = d
	}
}

// WithImageTimeout sets the bound on podman run and pull (default 15m;
// outcome-quality LLD §S7 #8).
func WithImageTimeout(d time.Duration) ManagerOption {
	return func(m *Manager) {
		m.imageTimeout = d
	}
}

// WithUserNSMode sets the Podman user namespace mode for started containers.
func WithUserNSMode(mode string) ManagerOption {
	return func(m *Manager) {
		// Lowercased: podman's --userns is case-sensitive and the loader
		// accepts any case (GitHub #1218, onboarding hardening design D8).
		m.userNSMode = strings.ToLower(strings.TrimSpace(mode))
	}
}

// WithAllowHostUserns sets whether fallback to --userns=host is permitted.
func WithAllowHostUserns(allow bool) ManagerOption {
	return func(m *Manager) {
		m.allowHostUserns = allow
	}
}

// WithAgentMemoryLimit sets the default per-container memory limit in bytes.
//
// Zero leaves containers unbounded — the historical behaviour — and is
// reachable from `agent_memory_limit: "none"` or from an unreadable host
// total. NOT from an empty value, which derives: see Manager.agentMemoryLimit.
//
// A non-positive argument is IGNORED rather than applied, so a caller cannot
// accidentally unbound a manager by passing a computed zero.
func WithAgentMemoryLimit(bytes int64) ManagerOption {
	return func(m *Manager) {
		if bytes > 0 {
			m.agentMemoryLimit = bytes
		}
	}
}

// effectiveMemoryLimit resolves the limit for one container: its own value
// when it carries a positive one, otherwise the manager's default.
//
// A NON-POSITIVE per-container value falls through to the default rather than
// disabling it. A negative would otherwise fail the `> 0` test below and run
// unbounded — the same silent-unbounded shape ParseMemoryLimit refuses at
// config load, and it must not be reachable through the struct either.
func (m *Manager) effectiveMemoryLimit(config *ContainerConfig) int64 {
	if config != nil && config.MemoryLimit > 0 {
		return config.MemoryLimit
	}
	return m.agentMemoryLimit
}

// AgentMemoryLimitForTest exposes the resolved default so a wiring test in
// another package can prove the limit reached the manager, rather than only
// that some option was appended.
func (m *Manager) AgentMemoryLimitForTest() int64 { return m.agentMemoryLimit }

// WithAgentReadOnlyRoot runs agent containers with a read-only root, podman's
// own tmpfs off, bounded /run and /dev/shm tmpfs and disk-backed anonymous
// volumes for /tmp, /var/tmp and the agent's home (GitHub #569 R2).
func WithAgentReadOnlyRoot(on bool) ManagerOption {
	return func(m *Manager) { m.readOnlyRoot = on }
}

// WithAgentPidsLimit sets the agent container's --pids-limit; 0 emits none, so
// the host podman's default applies (GitHub #569 R3).
func WithAgentPidsLimit(n int) ManagerOption {
	return func(m *Manager) { m.pidsLimit = n }
}

// WithRunAsUser sets the value passed as podman --user for every container.
// Empty (the default) means trust the image's USER directive.
func WithRunAsUser(user string) ManagerOption {
	return func(m *Manager) {
		m.runAsUser = strings.TrimSpace(user)
	}
}

// WithDaemonSocketPath sets the host path to the daemon's unix socket,
// bind-mounted into NetworkDaemonOnly containers so they reach the
// daemon with no network device. Empty (the default) leaves daemon-only
// containers without daemon access (fail closed).
func WithDaemonSocketPath(path string) ManagerOption {
	return func(m *Manager) {
		m.daemonSocketPath = strings.TrimSpace(path)
	}
}

// WithDefaultNetwork sets the network policy for roles that don't
// specify one (runtime.default_network). An invalid non-empty value
// fails closed to daemon-only: a typo must not silently restore
// permissive container egress.
func WithDefaultNetwork(mode string) ManagerOption {
	return func(m *Manager) {
		nm := NetworkMode(strings.TrimSpace(mode))
		if nm == NetworkDefault {
			return
		}
		if !ValidNetworkMode(nm) {
			m.logger.Warn().Str("default_network", mode).
				Msg("runtime.default_network is not a valid network mode; falling back to daemon-only")
			m.defaultNetwork = NetworkDaemonOnly
			return
		}
		m.defaultNetwork = nm
	}
}

// WithMetrics sets the metrics instance for the manager.
func WithMetrics(metrics *Metrics) ManagerOption {
	return func(m *Manager) {
		m.metrics = metrics
	}
}

// WithLogger sets the logger used for Podman command diagnostics.
func WithLogger(logger zerolog.Logger) ManagerOption {
	return func(m *Manager) {
		m.logger = logger
	}
}

// WithPrometheusRegistry creates metrics with the given Prometheus registry.
// This is a convenience option that creates a new Metrics instance.
func WithPrometheusRegistry(registry *prometheus.Registry) ManagerOption {
	return func(m *Manager) {
		if registry != nil {
			m.metrics = NewMetrics(registry)
		}
	}
}

// New creates a new runtime Manager.
// It discovers podman from PATH if not explicitly configured.
func New(opts ...ManagerOption) (*Manager, error) {
	m := &Manager{
		defaultTimeout: 60 * time.Second,
		imageTimeout:   defaultImageTimeout,
		logger:         zerolog.Nop(),
		// The daemon's identity, for the D5 resolver (R3).
		daemonUID: os.Getuid(),
		daemonGID: os.Getgid(),
		rootless:  os.Geteuid() != 0,
	}

	for _, opt := range opts {
		opt(m)
	}

	// Discover podman binary
	if m.podmanPath == "" {
		path, err := spawn.LookPodman()
		if err != nil {
			return nil, &PodmanNotAvailableError{Err: err}
		}
		m.podmanPath = path
	}

	// Verify podman is working
	if err := m.verifyPodmanAvailable(); err != nil {
		return nil, err
	}

	return m, nil
}

// podmanVersionUsable reports whether a `podman version --format json`
// invocation proves podman works, EVEN IF the process itself errored.
//
// WHY THE EXIT STATUS IS NOT THE ANSWER. On 2026-08-16 the vornik-ee#66 CI
// E2E lane failed with `error="signal: killed"` while the captured output was
// a complete, valid version document: podman had answered correctly and was
// then killed when the 5s check timeout expired on a loaded nested-podman
// runner. The daemon concluded podman was unavailable, scheduler
// initialisation failed, /healthz never came up, and the lane timed out.
//
// A slow-but-functional podman must not take the daemon down. If the output
// parses as a version document naming a client version, podman is
// demonstrably working whatever happened to the process afterwards.
//
// The check stays strict where it matters: no output, truncated output,
// non-JSON noise, or well-formed JSON that is not a version document all
// remain failures. Only "it answered, then died" is forgiven.
func podmanVersionUsable(output []byte, err error) bool {
	if err == nil {
		return true
	}
	var doc struct {
		Client struct {
			Version string `json:"Version"`
		} `json:"Client"`
	}
	if jsonErr := json.Unmarshal(output, &doc); jsonErr != nil {
		return false
	}
	return strings.TrimSpace(doc.Client.Version) != ""
}

// versionProbeTimeout is how long the start of the daemon waits for `podman
// version`. A podman that is missing or fails is reported at once; only one that
// is slow, as on a busy machine after a reboot, uses the time (GitHub #1461).
const versionProbeTimeout = time.Minute

// verifyPodmanAvailable checks that podman is functional.
func (m *Manager) verifyPodmanAvailable() error {
	ctx, cancel := context.WithTimeout(context.Background(), versionProbeTimeout)
	defer cancel()

	var output []byte
	var err error
	if m.versionProbe != nil {
		output, err = m.versionProbe(ctx)
	} else {
		output, err = m.podman(ctx, "version", "--format", "json")
	}
	if err != nil && podmanVersionUsable(output, err) {
		// Answered, then died. See podmanVersionUsable — refusing to start
		// here cost the vornik-ee#66 E2E lane a full run.
		m.logger.Warn().
			Err(err).
			Str("command", m.podmanPath+" version --format json").
			Msg("podman version check errored but returned a valid version document — treating podman as available")
		return nil
	}
	if err != nil {
		m.logger.Error().
			Err(err).
			Str("command", m.podmanPath+" version --format json").
			Str("output", strings.TrimSpace(string(output))).
			Msg("podman availability check failed")
		return &PodmanNotAvailableError{Err: fmt.Errorf("podman version check failed: %w - output: %s", err, string(output))}
	}
	return nil
}

// recordPodmanError is a helper to record podman errors with nil safety.
func (m *Manager) recordPodmanError(operation string) {
	if m.metrics != nil {
		m.metrics.RecordPodmanError(operation)
	}
}

// buildPreImageArgs builds the podman run argument list up to (but not
// including) the image name and any userns flags, so callers can splice
// those in before appending the image.
func (m *Manager) buildPreImageArgs(config *ContainerConfig) []string {
	args := []string{"run", "--detach", "--replace"}

	// Container name
	args = append(args, "--name", ContainerName(config.ProjectID, config.Role, config.TaskID))

	// Labels
	labels := StandardLabelSet(config.ProjectID, config.Role, config.TaskID)
	for k, v := range labels {
		args = append(args, "--label", fmt.Sprintf("%s=%s", k, v))
	}

	// Resolve the effective network policy: a role's explicit
	// ContainerConfig.Network wins; an empty value falls back to the
	// daemon's configured default (runtime.default_network, via
	// WithDefaultNetwork). This is how "daemon-only by default" works
	// without annotating every role — an operator opts a role OUT with
	// an explicit network:egress (e.g. a build role that needs egress).
	effectiveNetwork := config.Network
	if effectiveNetwork == "" {
		effectiveNetwork = m.defaultNetwork
	}

	// Environment variables. For NetworkDaemonOnly the container has no
	// network device, so the daemon + LLM endpoints (both target the
	// daemon) are rewritten to the bind-mounted unix socket.
	for k, v := range daemonOnlyEnv(withDependencyEnv(config), effectiveNetwork, m.daemonSocketPath) {
		args = append(args, "--env", fmt.Sprintf("%s=%s", k, v))
	}

	// Resource limits
	if config.CPUQuota > 0 {
		args = append(args, "--cpu-quota", strconv.FormatInt(config.CPUQuota, 10))
	}
	// --memory with --memory-swap equal to it: a bounded agent has no swap
	// (GitHub #379; design 08 "Change 2026-10-17"). Unbounded emits neither.
	args = append(args, spawn.MemoryLimitFlags(m.effectiveMemoryLimit(config))...)
	if m.pidsLimit > 0 {
		args = append(args, "--pids-limit", strconv.Itoa(m.pidsLimit))
	}
	args = append(args, m.readOnlyRootArgs()...)

	// Volume mounts for agent runtime contract.
	// Input is read-only: the host writes task.json, the container reads it.
	if config.InputDir != "" {
		args = append(args, "--volume", fmt.Sprintf("%s:/app/input:ro,Z", config.InputDir))
	}
	if config.OutputDir != "" {
		args = append(args, "--volume", fmt.Sprintf("%s:/app/output:rw,Z", config.OutputDir))
	}
	if config.WorkspaceDir != "" {
		args = append(args, "--volume", fmt.Sprintf("%s:/app/workspace:rw,Z", config.WorkspaceDir))
	}
	if config.ProjectDir != "" {
		// Use :z (shared) not :Z (private) — the project dir is shared
		// across containers for the same project. :Z would relabel it
		// with a private MCS category that blocks subsequent containers.
		args = append(args, "--volume", fmt.Sprintf("%s:/app/workspace/project:rw,z", config.ProjectDir))
	}
	for _, dep := range config.DependencyMounts {
		// Read-only, shared label. The tree is content-addressed, so one
		// materialisation is mounted by every container that needs it;
		// :Z would relabel it with a private MCS category that blocks
		// the next container (same reason the project dir uses :z).
		args = append(args, "--volume", dep.VolumeSpec())
	}
	if config.ProjectGitDir != "" {
		// Bind-mount the project's .git at its original host path.
		// A git worktree's .git file contains an absolute host path like
		// "gitdir: /var/lib/vornik/workspaces/<project>/.git/worktrees/<branch>";
		// without this mount the agent container can't run git commands
		// from inside the worktree because that path doesn't exist in
		// the container's filesystem. Shared label (:z) — multiple
		// containers from the same project may share the main .git dir
		// for object storage and cross-worktree refs.
		args = append(args, "--volume", fmt.Sprintf("%s:%s:ro,z", config.ProjectGitDir, config.ProjectGitDir))
	}

	// Working directory (agent runtime contract)
	args = append(args, "--workdir", "/app/workspace")

	// Security hardening. Agent containers run arbitrary LLM-directed code,
	// so we strip every Linux capability and block privilege gain by default.
	args = append(args,
		"--security-opt", "no-new-privileges",
		"--cap-drop", "ALL",
	)
	// Force a non-root identity when the operator configured runtime.run_as_user.
	// Empty (the default) trusts the image's own USER directive so images that
	// already run as non-root (or depend on rootless uid mapping) keep working.
	if m.runAsUser != "" {
		args = append(args, "--user", m.runAsUser)
	}

	// Per-role network policy (see ContainerConfig.Network). The default
	// (NetworkDefault) appends nothing, preserving rootless podman's
	// slirp4netns egress so no existing role breaks. Roles can opt into
	// none / host / daemon-only. See https://docs.vornik.io
	// finding #1 and the mitigation plan §7.1.
	//
	// see LLD § https://docs.vornik.io § 5
	// "Tenancy and Project Isolation".
	if val, ok := effectiveNetwork.podmanNetworkArg(); ok {
		args = append(args, "--network", val)
	}

	// daemon-only: bind-mount the daemon unix socket so the agent can
	// still reach the daemon (MCP + LLM) despite --network=none. The env
	// rewrite above points VORNIK_API_URL / VORNIK_LLM_ENDPOINT at it.
	//
	// --security-opt label=disable is required under SELinux (enforcing):
	// a unix-socket connect() is authorised as `connectto` against the
	// LISTENING process's domain (the daemon), NOT the socket file's
	// label — so relabeling the mount (:z/:Z) does NOT grant access
	// (verified on Fedora/netavark). label=disable is the idiomatic
	// podman approach for host-socket access (same as docker.sock). It
	// is an acceptable trade here: the egress threat is fully handled by
	// --network=none, and the container is still no-network + non-root
	// (--user) + scoped read-only mounts; SELinux confinement is dropped
	// only to reach the one daemon socket.
	//
	// If no socket is configured we omit the mount and leave the
	// container at --network=none (fail closed): better no daemon access
	// than silent egress.
	if effectiveNetwork == NetworkDaemonOnly && m.daemonSocketPath != "" {
		args = append(args,
			"--security-opt", "label=disable",
			"--volume", fmt.Sprintf("%s:%s:ro", m.daemonSocketPath, DaemonOnlySocketContainerPath))
	}

	return args
}

// withDependencyEnv adds the variables the project's materialised dependency
// trees need (pip: PYTHONPATH and a PATH prefix; go: GOMODCACHE and the
// settings that keep go offline), leaving the config's own env untouched.
//
// A project with no manifest produces no mounts and therefore NO injection at
// all — not an empty variable, not a path that does not exist. An env var
// pointing at a missing directory is the kind of thing that works until an
// ecosystem decides it is an error, and the common case must not depend on
// that (design §5.4).
//
// The mount's bin dir is PREPENDED to the PATH in config, so a project's pinned
// tool beats a same-named one baked into the image. withImagePath puts the
// image's PATH there when the role sets none.
func withDependencyEnv(config *ContainerConfig) map[string]string {
	extra := projectdeps.InjectEnv(config.DependencyMounts, config.EnvVars)
	if len(extra) == 0 {
		return config.EnvVars
	}
	merged := make(map[string]string, len(config.EnvVars)+len(extra))
	for k, v := range config.EnvVars {
		merged[k] = v
	}
	for k, v := range extra {
		merged[k] = v
	}
	return merged
}

// withImagePath returns config with the image's own PATH in EnvVars when a pip
// tree is mounted and the role sets no PATH; otherwise config itself. podman's
// --env PATH replaces the image's, so the packages' scripts can only go in front
// of a value the daemon knows (GitHub #1265). When it cannot be read, the agent
// starts with the image's PATH untouched: packages import, scripts are not found.
func (m *Manager) withImagePath(ctx context.Context, config *ContainerConfig) *ContainerConfig {
	hasPip := slices.ContainsFunc(config.DependencyMounts, func(d projectdeps.Mount) bool {
		return d.Ecosystem == projectdeps.EcosystemPip
	})
	if !hasPip || config.EnvVars["PATH"] != "" {
		return config
	}
	path, err := m.readImagePath(ctx, config.Image)
	if errors.Is(err, errImageNotLocal) {
		if err = m.pullImage(ctx, config.Image); err == nil {
			path, err = m.readImagePath(ctx, config.Image)
		}
	}
	if err != nil {
		m.logger.Warn().Err(err).
			Str("task_id", config.TaskID).
			Str("project_id", config.ProjectID).
			Str("image", config.Image).
			Msg("could not read the agent image's PATH; the project's Python packages import, but their scripts are not on PATH")
		return config
	}
	withPath := *config
	withPath.EnvVars = make(map[string]string, len(config.EnvVars)+1)
	maps.Copy(withPath.EnvVars, config.EnvVars)
	withPath.EnvVars["PATH"] = path
	return &withPath
}

// daemonOnlyEnv returns the env map to inject. For NetworkDaemonOnly
// with a configured socket it returns a copy with the daemon + LLM
// endpoints rewritten to the bind-mounted unix socket; otherwise it
// returns env unchanged. Both endpoints target the daemon in the
// default deployment shape (VORNIK_API_URL → daemon API,
// VORNIK_LLM_ENDPOINT → runtime.agent_llm.endpoint = the daemon), so
// both move to the socket. The bridge appends its own /api/v1 path, so
// VORNIK_API_URL carries only the socket; the agent entrypoint expects
// the LLM base path, so VORNIK_LLM_ENDPOINT keeps the /api/v1 suffix.
func daemonOnlyEnv(env map[string]string, mode NetworkMode, socketPath string) map[string]string {
	if mode != NetworkDaemonOnly || socketPath == "" {
		return env
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = v
	}
	sockURL := "unix://" + DaemonOnlySocketContainerPath
	if _, ok := out["VORNIK_API_URL"]; ok {
		out["VORNIK_API_URL"] = sockURL
	}
	if _, ok := out["VORNIK_LLM_ENDPOINT"]; ok {
		out["VORNIK_LLM_ENDPOINT"] = sockURL + "/api/v1"
	}
	// VORNIK_MEM_URL is a daemon base the entrypoint appends /api/v1/...
	// to (built-in memory_search tool), so it carries only the socket.
	if _, ok := out["VORNIK_MEM_URL"]; ok {
		out["VORNIK_MEM_URL"] = sockURL
	}
	return out
}

func redactPodmanArgs(args []string) []string {
	redacted := make([]string, len(args))
	copy(redacted, args)
	for i := 0; i < len(redacted); i++ {
		if redacted[i] != "--env" || i+1 >= len(redacted) {
			continue
		}
		key, _, ok := strings.Cut(redacted[i+1], "=")
		if !ok {
			redacted[i+1] = "<redacted>"
			continue
		}
		redacted[i+1] = key + "=<redacted>"
		i++
	}
	return redacted
}

// StartContainer starts a new agent container with the given configuration.
// Returns the container ID on success.
//
// When userNSMode is explicitly configured, it is used directly with no
// fallback. When unconfigured, StartContainer tries progressively less
// isolated user namespace modes: default → keep-id → host, and keep-id →
// host when rootless (the default namespace cannot give a non-root agent its
// bind mounts there; design D6). This handles
// SELinux hosts and systems without /etc/subuid entries where newuidmap
// fails under systemd's NoNewPrivileges (host mode bypasses newuidmap
// entirely and works on any Linux host).
func (m *Manager) StartContainer(ctx context.Context, config *ContainerConfig) (string, error) {
	if err := config.Validate(); err != nil {
		return "", fmt.Errorf("invalid container config: %w", err)
	}

	start := time.Now()
	preImageArgs := m.buildPreImageArgs(m.withImagePath(ctx, config))

	// If the operator explicitly chose a userns mode, honour it with a single
	// attempt (no auto-fallback — they know what they want).  If the failure
	// is the pause-process issue, repairPauseProcess may allow one retry.
	//
	// The D5 resolver is applied PER ATTEMPT (attemptArgs): a configured
	// keep-id and the chain's keep-id attempt both get the synthesised --user;
	// the default attempt never does (onboarding-hardening-design.md D5 R1).
	if m.userNSMode != "" {
		args := m.attemptArgs(ctx, config, preImageArgs, m.userNSMode, m.userNSMode)
		id, err := m.runStartAttempt(ctx, config, args, m.userNSMode, start)
		if err != nil {
			repaired, note := m.repairPauseProcess(ctx, []byte(err.Error()))
			if repaired {
				return m.runStartAttempt(ctx, config, args, m.userNSMode, start)
			}
			return "", withNote(err, note)
		}
		return id, nil
	}

	// Auto-fallback chain for rootless Podman on hosts where newuidmap may
	// fail (SELinux, missing subuid, systemd NoNewPrivileges on the helper).
	type usernsTry struct {
		userns string // flag value, empty = default (no --userns flag)
		label  string // human-readable for logs
	}
	tries := []usernsTry{
		{"", "default"},
		{"keep-id", "keep-id"},
	}
	// Rootless: skip the default namespace (onboarding-hardening design D6,
	// GitHub #663). It starts the container fine and then the agent, a
	// non-root uid in the image, cannot use its bind mounts, so no start-time
	// failure ever moved the chain on to keep-id. keep-id is the mode that
	// works for a rootless host bind mount; host stays the last resort.
	if m.rootless {
		tries = tries[1:]
	}
	if m.allowHostUserns {
		tries = append(tries, usernsTry{"host", "host"})
	}

	for i, try := range tries {
		args := m.attemptArgs(ctx, config, preImageArgs, try.userns, try.label)

		if i == 0 {
			m.logger.Info().
				Str("task_id", config.TaskID).
				Str("project_id", config.ProjectID).
				Str("image", config.Image).
				Strs("args", redactPodmanArgs(args)).
				Msg("starting podman container")
		}

		output, err := m.runPodmanCommand(ctx, args)
		if err != nil {
			if i < len(tries)-1 && isRootlessUserNSError(output) {
				m.logger.Warn().
					Str("task_id", config.TaskID).
					Str("project_id", config.ProjectID).
					Str("image", config.Image).
					Str("retry_userns", tries[i+1].label).
					Msg("podman run hit rootless user namespace setup failure, retrying with --userns=" + tries[i+1].userns)
				continue
			}
			// Last userns mode exhausted — if the failure is a stale
			// pause process, repair it if that harms no one and retry the
			// last mode once more before giving up.
			repaired, note := m.repairPauseProcess(ctx, output)
			if repaired {
				retryArgs := m.attemptArgs(ctx, config, preImageArgs, try.userns, try.label+" (post-migrate)")
				return m.runStartAttempt(ctx, config, retryArgs, try.label+" (post-migrate)", start)
			}
			m.recordPodmanError("start")
			m.logger.Error().
				Err(err).
				Str("task_id", config.TaskID).
				Str("project_id", config.ProjectID).
				Str("image", config.Image).
				Str("output", strings.TrimSpace(string(output))).
				Msg("podman run failed")
			return "", withNote(fmt.Errorf("podman run failed: %w", enrichStartError(err, output)), note)
		}

		containerID := startedContainerID(output)
		if containerID == "" {
			m.recordPodmanError("start")
			m.logger.Error().
				Str("task_id", config.TaskID).
				Str("project_id", config.ProjectID).
				Str("image", config.Image).
				Msg("podman run returned empty container id")
			return "", fmt.Errorf("podman run did not return a container ID")
		}

		m.logger.Info().
			Str("task_id", config.TaskID).
			Str("project_id", config.ProjectID).
			Str("container_id", containerID).
			Str("userns", try.label).
			Msg("podman container started")

		if m.metrics != nil {
			m.metrics.RecordContainerStarted(config.ProjectID, time.Since(start).Seconds())
		}

		return containerID, nil
	}

	return "", fmt.Errorf("podman run failed: all user namespace modes exhausted")
}

var fullContainerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// startedContainerID finds the id in what a successful `podman run --detach`
// printed. The output holds stderr too: the messages of a pull, or a warning.
// All of it was taken for the id, so the first task on a machine without the
// agent image failed while its agent ran (GitHub #1576).
func startedContainerID(output []byte) string {
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	for _, line := range lines {
		if id := strings.TrimSpace(line); fullContainerID.MatchString(id) {
			return id
		}
	}
	return strings.TrimSpace(lines[len(lines)-1])
}

// runStartAttempt executes a single podman run attempt and handles success/failure logging.
func (m *Manager) runStartAttempt(ctx context.Context, config *ContainerConfig, args []string, userns string, start time.Time) (string, error) {
	m.logger.Info().
		Str("task_id", config.TaskID).
		Str("project_id", config.ProjectID).
		Str("image", config.Image).
		Strs("args", redactPodmanArgs(args)).
		Msg("starting podman container")

	output, err := m.runPodmanCommand(ctx, args)
	if err != nil {
		m.recordPodmanError("start")
		m.logger.Error().
			Err(err).
			Str("task_id", config.TaskID).
			Str("project_id", config.ProjectID).
			Str("image", config.Image).
			Str("output", strings.TrimSpace(string(output))).
			Msg("podman run failed")
		return "", fmt.Errorf("podman run failed: %w", enrichStartError(err, output))
	}

	containerID := startedContainerID(output)
	if containerID == "" {
		m.recordPodmanError("start")
		m.logger.Error().
			Str("task_id", config.TaskID).
			Str("project_id", config.ProjectID).
			Str("image", config.Image).
			Msg("podman run returned empty container id")
		return "", fmt.Errorf("podman run did not return a container ID")
	}

	m.logger.Info().
		Str("task_id", config.TaskID).
		Str("project_id", config.ProjectID).
		Str("container_id", containerID).
		Str("userns", userns).
		Msg("podman container started")

	if m.metrics != nil {
		m.metrics.RecordContainerStarted(config.ProjectID, time.Since(start).Seconds())
	}

	return containerID, nil
}

// readImageUIDAgnostic is the default imageLabelFunc (D5 R5): one `podman
// image inspect` of the pinned image for its id and labels (57 ms on the
// 1.3 GB image, measured 2026-09-18). The label is presence-based, through the
// same agentuser.UIDAgnostic the doctor uses.
func (m *Manager) readImageUIDAgnostic(ctx context.Context, image string) (string, bool, error) {
	out, err := m.inspectImage(ctx, image, "{{.Id}}\t{{json .Labels}}")
	if err != nil {
		return "", false, err
	}
	id, raw, ok := strings.Cut(out, "\t")
	if !ok || strings.TrimSpace(id) == "" {
		return "", false, fmt.Errorf("podman image inspect %s: unexpected output %q", image, out)
	}
	var labels map[string]string
	if err := json.Unmarshal([]byte(raw), &labels); err != nil {
		return "", false, fmt.Errorf("podman image inspect %s: labels: %w", image, err)
	}
	return strings.TrimSpace(id), agentuser.UIDAgnostic(labels), nil
}

// readImagePath reads the PATH the image sets.
func (m *Manager) readImagePath(ctx context.Context, image string) (string, error) {
	out, err := m.inspectImage(ctx, image, "{{json .Config.Env}}")
	if err != nil {
		return "", err
	}
	// The answer is the last line: podman's warnings share its output.
	var env []string
	if err := json.Unmarshal([]byte(out[strings.LastIndexByte(out, '\n')+1:]), &env); err != nil {
		return "", fmt.Errorf("podman image inspect %s: environment: %w", image, err)
	}
	for _, kv := range env {
		if path, ok := strings.CutPrefix(kv, "PATH="); ok && path != "" {
			return path, nil
		}
	}
	return "", fmt.Errorf("podman image inspect %s: the image sets no PATH", image)
}

// inspectImage runs one bounded `podman image inspect` of the pinned image and
// returns its trimmed output; errImageNotLocal when the image is absent.
func (m *Manager) inspectImage(ctx context.Context, image, format string) (string, error) {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := m.podman(c, "image", "inspect", "--format", format, image)
	out := strings.TrimSpace(string(raw))
	if err != nil {
		if isImageNotLocal(raw) {
			err = errImageNotLocal
		}
		return "", fmt.Errorf("podman image inspect %s: %w (%s)", image, err, out)
	}
	return out, nil
}

// errImageNotLocal: `podman image inspect` answered that the image is not in
// local storage (podman's "image not known" / "no such image"), so a pull can
// make the label readable. Any other inspect failure is not this error.
var errImageNotLocal = errors.New("image is not in local storage")

// isImageNotLocal recognises podman's answer for an absent image.
func isImageNotLocal(output []byte) bool {
	msg := strings.ToLower(string(output))
	return strings.Contains(msg, "image not known") || strings.Contains(msg, "no such image")
}

// pullImage pulls the pinned image through the imagePullFunc seam.
func (m *Manager) pullImage(ctx context.Context, image string) error {
	if m.imagePullFunc != nil {
		return m.imagePullFunc(ctx, image)
	}
	return m.pullAgentImage(ctx, image)
}

// pullAgentImage is the default imagePullFunc: one `podman pull --quiet` of
// the pinned image through spawn.PodmanControl, on the start's context (the
// `podman run` it precedes would have pulled the same image, unbounded).
func (m *Manager) pullAgentImage(ctx context.Context, image string) error {
	out, err := m.podman(ctx, "pull", "--quiet", image)
	if err != nil {
		return fmt.Errorf("podman pull %s: %w (%s)", image, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// synthesisedUser applies the D5 resolver (internal/agentuser, R3) to ONE
// podman run attempt and returns the --user to add for it, or "" for none.
//
// Only the label row adds anything here: a configured run_as_user is already
// in the pre-image args (so it appears once), and every other row means "the
// image's own USER". The label is read only when the resolver says it
// matters — rootless, keep-id, run_as_user empty — so the default attempt of
// the fallback chain and every rootful start cost no inspect.
//
// The inspect runs on every label-eligible attempt rather than being cached
// by image reference: a re-pull or retag gives a new image id, and the id can
// only be learned by the same inspect. What is kept per image id is the R7
// log line. An image that is not local yet (podman run would pull it) is
// pulled first and inspected again (D5 residual 2, 2026-10-12, GitHub #161);
// only when that pull or re-inspect fails does the start fall back to the
// image's USER, as before D5, with a warning naming why.
func (m *Manager) synthesisedUser(ctx context.Context, image, userns, attempt string) string {
	if _, why := agentuser.Resolve(m.runAsUser, userns, m.rootless, false, m.daemonUID, m.daemonGID); why != agentuser.ReasonUnlabelled {
		return ""
	}
	read := m.imageLabelFunc
	if read == nil {
		read = m.readImageUIDAgnostic
	}
	id, agnostic, err := read(ctx, image)
	if errors.Is(err, errImageNotLocal) {
		// D5 residual 2 (GitHub #161): the image is not local yet (first
		// start after an alias change). podman run would pull it and run it
		// as its baked uid; pull it first so the label decides the --user.
		if perr := m.pullImage(ctx, image); perr != nil {
			m.logger.Warn().Err(perr).
				Str("image", image).
				Str("attempt", attempt).
				Msg("could not pull the agent image to read its uid-agnostic label (D5)")
		} else {
			id, agnostic, err = read(ctx, image)
		}
	}
	if err != nil {
		m.logger.Warn().Err(err).
			Str("image", image).
			Str("attempt", attempt).
			Msg("could not read the agent image's uid-agnostic label; starting with the image's own USER (D5)")
		return ""
	}
	user, why := agentuser.Resolve(m.runAsUser, userns, m.rootless, agnostic, m.daemonUID, m.daemonGID)
	if !why.Synthesised() {
		return ""
	}
	m.synthMu.Lock()
	first := !m.synthLogged[id]
	if first {
		if m.synthLogged == nil {
			m.synthLogged = map[string]bool{}
		}
		m.synthLogged[id] = true
	}
	m.synthMu.Unlock()
	if first {
		m.logger.Info().
			Str("image", image).
			Str("image_id", id).
			Int("daemon_uid", m.daemonUID).
			Str("attempt", attempt).
			Str("reason", string(why)).
			Str("user", user).
			Msg(synthesisedUserLogMsg)
	}
	return user
}

// attemptArgs builds the full argv of one podman run attempt: the pre-image
// args, the attempt's --userns, the D5 --user when the resolver synthesises
// one (exactly once, before the image), then the image.
func (m *Manager) attemptArgs(ctx context.Context, config *ContainerConfig, preImageArgs []string, userns, attempt string) []string {
	args := make([]string, 0, min(len(preImageArgs)+5, maxPodmanArgs))
	args = append(args, preImageArgs...)
	if userns != "" {
		args = append(args, "--userns", userns)
	}
	if user := m.synthesisedUser(ctx, config.Image, userns, attempt); user != "" {
		args = append(args, "--user", user)
	}
	return append(args, config.Image)
}

// RunArgsForTest returns the argv StartContainer would run for one userns
// attempt ("" = the default namespace). The podman e2e lane uses it to run
// `id -u` with exactly the flags the runtime builds (D5 R8).
func (m *Manager) RunArgsForTest(ctx context.Context, config *ContainerConfig, userns string) ([]string, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	label := userns
	if label == "" {
		label = "default"
	}
	return m.attemptArgs(ctx, config, m.buildPreImageArgs(m.withImagePath(ctx, config)), userns, label), nil
}

func (m *Manager) runPodmanCommand(ctx context.Context, args []string) ([]byte, error) {
	if len(args) > 0 && args[0] == "run" {
		// A run the spawn law refuses must not get to remove anything first:
		// check it before the pre-start removal (the test seam has no law).
		if m.execPodman == nil {
			if _, err := spawn.PodmanAgent(ctx, m.podmanPath, args); err != nil {
				return nil, err
			}
		}
		if err := m.removeSameNamed(ctx, args); err != nil {
			return []byte(err.Error()), err
		}
	}
	return m.podman(ctx, args...)
}

// agentHome is the agent image's home directory (the agent runtime contract,
// design 09); the read-only root gives it a disk-backed anonymous volume.
const agentHome = "/home/vornik"

// readOnlyRootArgs is the read-only root of GitHub #569 R2, measured together
// on the reference host. --read-only-tmpfs=false is load-bearing: podman's
// default would mount its tmpfs over the /tmp and /var/tmp volumes, putting
// every write in unreclaimable memory after all.
func (m *Manager) readOnlyRootArgs() []string {
	if !m.readOnlyRoot {
		return nil
	}
	return []string{
		"--read-only", "--read-only-tmpfs=false",
		"--tmpfs", "/run:rw,size=16m,mode=1777",
		"--tmpfs", "/dev/shm:rw,size=64m,mode=1777",
		"--volume", "/tmp", "--volume", "/var/tmp", "--volume", agentHome,
	}
}

// removeSameNamed removes any container already holding this run's --name,
// its anonymous volumes with it, before every start attempt: --replace removes
// the old container but leaks its anonymous volumes (measured, GitHub #569
// H4). No such container is the usual answer and not an error; any other
// failure aborts the attempt rather than letting --replace leak.
func (m *Manager) removeSameNamed(ctx context.Context, runArgs []string) error {
	i := slices.Index(runArgs, "--name")
	if i < 0 || i+1 >= len(runArgs) {
		return nil
	}
	name := runArgs[i+1]
	out, err := m.podman(ctx, "rm", "--force", "--volumes", name)
	if err == nil || isNoSuchContainer(out) {
		return nil
	}
	m.recordPodmanError("remove")
	return fmt.Errorf("removing a container left with the name %s before starting: %w - output: %s", name, err, strings.TrimSpace(string(out)))
}

func isNoSuchContainer(out []byte) bool {
	return strings.Contains(strings.ToLower(string(out)), "no such container")
}

// podman runs one podman invocation through the process-spawn law's kinds
// (internal/spawn): `run` is PodmanAgent, which accepts only the pinned agent
// image and the flags this manager emits; every other verb is PodmanControl.
// A refused argv returns the refusal and starts nothing. Output is combined,
// as every caller here parses or reports both streams.
//
// It is also where every verb gets its bound (outcome-quality LLD §S7 #8,
// GitHub #142): run and pull get imageTimeout, wait gets none (WaitForExit
// bounds it by the step timeout), every other verb gets defaultTimeout. The
// bound only shortens a call; a caller's tighter deadline is kept. When the
// bound — not the caller — ended the call, the error names the verb and the
// bound and wraps context.DeadlineExceeded.
func (m *Manager) podman(ctx context.Context, args ...string) ([]byte, error) {
	run := m.execPodman
	if run == nil {
		run = m.spawnPodman
	}
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	bound := m.podmanBound(verb)
	if bound <= 0 {
		return run(ctx, args)
	}
	bctx, cancel := context.WithTimeoutCause(ctx, bound, errPodmanBound)
	defer cancel()
	out, err := run(bctx, args)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(bctx), errPodmanBound) {
		// The exec error is os/exec's "signal: killed", deliberately dropped:
		// the step-outcome refiner reads that literal as a container kill
		// (ClassContainerKilled), which this is not — the same reason
		// WaitForExit keeps it out of its message.
		err = fmt.Errorf("podman %s did not finish within %s (the runtime's bound for this verb): %w",
			verb, bound, context.DeadlineExceeded)
	}
	return out, err
}

// defaultImageTimeout bounds podman run and pull when WithImageTimeout is not
// set: both may transfer an image (about 1.3 GB for the agent image), so the
// 60s control bound would fail a cold first start on a slow link. Half the
// 30m default step timeout (outcome-quality LLD §S7 #8).
const defaultImageTimeout = 15 * time.Minute

// errPodmanBound is the cause podman() records on a call its own bound ended,
// so it can tell its bound from the caller's deadline or cancel.
var errPodmanBound = errors.New("podman verb bound")

// podmanBound returns the bound podman() applies to verb; 0 means none.
func (m *Manager) podmanBound(verb string) time.Duration {
	switch verb {
	case "wait":
		return 0
	case "run", "pull":
		if m.imageTimeout > 0 {
			return m.imageTimeout
		}
		return defaultImageTimeout
	}
	return m.defaultTimeout
}

// spawnPodman is the production execPodman.
func (m *Manager) spawnPodman(ctx context.Context, args []string) ([]byte, error) {
	var (
		cmd *spawn.Cmd
		err error
	)
	if len(args) > 0 && args[0] == "run" {
		cmd, err = spawn.PodmanAgent(ctx, m.podmanPath, args)
	} else {
		cmd, err = spawn.PodmanControl(ctx, m.podmanPath, args)
	}
	if err != nil {
		return nil, err
	}
	return cmd.CombinedOutput()
}

// isRootlessUserNSError is the fallback chain's trigger. The classifier lives
// in internal/agentuser so the doctor's throwaway default-namespace start (D5
// R6) decides "would the runtime reach keep-id" by the same rule.
func isRootlessUserNSError(output []byte) bool {
	return agentuser.IsUserNSSetupError(output)
}

// isPauseProcessError returns true when the failure is Podman's
// infrastructure pause process, not the container itself.  The pause
// process holds the rootless user namespace; `podman system migrate` can
// repair it (repairPauseProcess).
func isPauseProcessError(output []byte) bool {
	msg := strings.ToLower(string(output))
	return strings.Contains(msg, "unable to create a new pause process") ||
		(strings.Contains(msg, "invalid internal status") && strings.Contains(msg, "newuidmap"))
}

// repairPauseProcess runs `podman system migrate` when a start failed on a
// broken pause process. The command stops EVERY container of the user, other
// programs' included, so it runs only when podman lists no live container at
// all (GitHub #1370). An agent of this daemon counts too: it is another step's
// work. repaired means the caller starts the container again; note is what the
// start's error adds when it was not repaired.
func (m *Manager) repairPauseProcess(ctx context.Context, output []byte) (repaired bool, note string) {
	if !isPauseProcessError(output) {
		return false, ""
	}
	const command = "`podman system migrate` can repair podman's pause process, but it stops every container of this user"
	switch live, err := m.countLiveContainers(ctx); {
	case err != nil:
		note = fmt.Sprintf("%s; it was not run, because the containers could not be listed (%v)", command, err)
		m.logger.Error().Msg(note)
		return false, note
	case live > 0:
		note = fmt.Sprintf("%s; it was not run, because there are %d live container(s). Run it when they may stop", command, live)
		m.logger.Error().Int("live_containers", live).Msg(note)
		return false, note
	}

	m.logger.Warn().Msg("podman's pause process is broken and no container of this user is live: running `podman system migrate`")
	migrateCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if out, err := m.podman(migrateCtx, "system", "migrate"); err != nil {
		note = command + "; it was run and failed"
		m.logger.Error().Err(err).Str("output", strings.TrimSpace(string(out))).Msg(note)
		return false, note
	}
	m.logger.Info().Msg("podman system migrate succeeded, starting the container again")
	return true, ""
}

// countLiveContainers counts the user's containers, of any program, that have
// not ended. A state it does not know counts as live. An unreadable list is an
// error, never zero.
func (m *Manager) countLiveContainers(ctx context.Context) (int, error) {
	out, err := m.podman(ctx, "ps", "--all", "--format", "json") // without --all, podman leaves out paused ones
	if err != nil {
		return 0, fmt.Errorf("podman ps: %w - output: %s", err, strings.TrimSpace(string(out)))
	}
	var rows []podmanPsData
	if err := json.Unmarshal(out, &rows); err != nil {
		return 0, fmt.Errorf("read podman ps output: %w", err)
	}
	live := 0
	for _, r := range rows {
		switch strings.ToLower(r.State) {
		case "created", "configured", "exited", "stopped":
		default:
			live++
		}
	}
	return live, nil
}

// withNote adds the repair's note to a start error.
func withNote(err error, note string) error {
	if note == "" {
		return err
	}
	return fmt.Errorf("%w - %s", err, note)
}

func enrichStartError(err error, output []byte) error {
	msg := strings.TrimSpace(string(output))
	if !isRootlessUserNSError(output) {
		return fmt.Errorf("%w - output: %s", err, msg)
	}

	migrate := ""
	if !isPauseProcessError(output) { // else repairPauseProcess's note says it
		migrate = " run `podman system migrate` when every container of this user may stop (it stops them all),"
	}
	return fmt.Errorf(
		"%w - rootless podman user namespace setup failed; vornik retried with --userns=keep-id. Verify /etc/subuid and /etc/subgid for this user,%s or set `runtime.userns_mode: host` as a compatibility fallback - output: %s",
		err,
		migrate,
		msg,
	)
}

// StopContainer stops a running container gracefully.
// If force is true, it sends SIGKILL instead of SIGTERM.
func (m *Manager) StopContainer(ctx context.Context, containerID string, force bool) error {
	start := time.Now()

	args := []string{"stop"}
	if force {
		args = append(args, "--time", "0") // No grace period
	} else {
		args = append(args, "--time", "10") // 10 second grace period
	}
	args = append(args, containerID)

	output, err := m.podman(ctx, args...)
	if err != nil {
		// Check if container doesn't exist
		if strings.Contains(string(output), "no such container") {
			return &ContainerNotFoundError{ContainerID: containerID}
		}
		m.recordPodmanError("stop")
		return fmt.Errorf("podman stop failed: %w - output: %s", err, string(output))
	}

	// Record metrics - we need to get the project ID from container inspection
	// For now, we record without project_id (empty string) since we don't have it
	if m.metrics != nil {
		m.metrics.RecordContainerStopped("", time.Since(start).Seconds())
	}

	return nil
}

// RemoveContainer removes a stopped container.
// If force is true, it removes even if running.
func (m *Manager) RemoveContainer(ctx context.Context, containerID string, force bool) error {
	args := []string{"rm"}
	if force {
		args = append(args, "--force")
	}
	// The container's anonymous volumes (the read-only root's /tmp, /var/tmp
	// and home) go with it; a no-op for a container without any (#569 R4).
	args = append(args, "--volumes", containerID)

	output, err := m.podman(ctx, args...)
	if err != nil {
		// Check if container doesn't exist
		if strings.Contains(string(output), "no such container") {
			return nil // Already gone
		}
		m.recordPodmanError("remove")
		m.logger.Error().
			Err(err).
			Str("container_id", containerID).
			Str("output", strings.TrimSpace(string(output))).
			Msg("podman rm failed")
		return fmt.Errorf("podman rm failed: %w - output: %s", err, string(output))
	}

	return nil
}

// InspectContainer gets detailed information about a container.
func (m *Manager) InspectContainer(ctx context.Context, containerID string) (*Container, error) {
	args := []string{"inspect", "--format", "json", containerID}

	output, err := m.podman(ctx, args...)
	if err != nil {
		if strings.Contains(string(output), "no such container") {
			return nil, &ContainerNotFoundError{ContainerID: containerID}
		}
		m.recordPodmanError("inspect")
		return nil, fmt.Errorf("podman inspect failed: %w - output: %s", err, string(output))
	}

	// Parse inspect output
	var inspectData []podmanInspectData
	if err := json.Unmarshal(output, &inspectData); err != nil {
		return nil, fmt.Errorf("failed to parse podman inspect output: %w", err)
	}

	if len(inspectData) == 0 {
		return nil, &ContainerNotFoundError{ContainerID: containerID}
	}

	return parseInspectData(&inspectData[0]), nil
}

// podmanInspectData represents the JSON structure from podman inspect.
type podmanInspectData struct {
	Id     string              `json:"Id"`
	Name   string              `json:"Name"`
	Image  string              `json:"Image"`
	State  podmanInspectState  `json:"State"`
	Config podmanInspectConfig `json:"Config"`
}

type podmanInspectState struct {
	Status   string `json:"Status"`
	ExitCode int    `json:"ExitCode"`
	// OOMKilled is the kernel's verdict on whether this container was killed
	// for exceeding its memory limit. Authoritative, and the reason the OOM
	// counter does not infer from exit 137: a container stopped with
	// force=true exits 137 too.
	OOMKilled bool `json:"OOMKilled"`
}

type podmanInspectConfig struct {
	Labels map[string]string `json:"Labels"`
}

func parseInspectData(data *podmanInspectData) *Container {
	// Strip leading / from container name
	name := strings.TrimPrefix(data.Name, "/")

	// Extract labels
	container := &Container{
		ID:       data.Id,
		Name:     name,
		Image:    data.Image,
		ExitCode: data.State.ExitCode,
		Status:   parseStatus(data.State.Status),
	}

	// Extract labels
	if data.Config.Labels != nil {
		container.OOMKilled = data.State.OOMKilled
		container.ProjectID = data.Config.Labels[LabelProjectID]
		container.Role = data.Config.Labels[LabelRole]
		container.TaskID = data.Config.Labels[LabelTaskID]
	}

	return container
}

// ListContainers lists all containers matching the given filters.
// If no filters are provided, lists all vornik-managed containers.
func (m *Manager) ListContainers(ctx context.Context, filters map[string]string) ([]*Container, error) {
	args := []string{"ps", "--all", "--format", "json"}

	// Default to showing all vornik-managed containers
	if filters == nil {
		args = append(args, "--filter", "label="+LabelManaged+"="+LabelValueTrue)
	} else {
		for k, v := range filters {
			args = append(args, "--filter", fmt.Sprintf("label=%s=%s", k, v))
		}
	}

	output, err := m.podman(ctx, args...)
	if err != nil {
		m.recordPodmanError("list")
		return nil, fmt.Errorf("podman ps failed: %w - output: %s", err, string(output))
	}

	// Parse output
	var psData []podmanPsData
	if len(output) > 0 {
		if err := json.Unmarshal(output, &psData); err != nil {
			return nil, fmt.Errorf("failed to parse podman ps output: %w", err)
		}
	}

	containers := make([]*Container, 0, len(psData))
	for i := range psData {
		containers = append(containers, parsePsData(&psData[i]))
	}

	return containers, nil
}

// podmanPsData represents the JSON structure from podman ps --format json.
type podmanPsData struct {
	Id       string            `json:"ID"`
	Names    []string          `json:"Names"`
	Image    string            `json:"Image"`
	State    string            `json:"State"`
	ExitCode int               `json:"ExitCode"`
	Labels   map[string]string `json:"Labels"`
}

func parsePsData(data *podmanPsData) *Container {
	name := ""
	if len(data.Names) > 0 {
		name = strings.TrimPrefix(data.Names[0], "/")
	}

	container := &Container{
		ID:       data.Id,
		Name:     name,
		Image:    data.Image,
		ExitCode: data.ExitCode,
		Status:   parseStatus(data.State),
	}

	// Extract labels
	if data.Labels != nil {
		container.ProjectID = data.Labels[LabelProjectID]
		container.Role = data.Labels[LabelRole]
		container.TaskID = data.Labels[LabelTaskID]
	}

	return container
}

// GetContainerByTask finds a container by its task ID.
func (m *Manager) GetContainerByTask(ctx context.Context, taskID string) (*Container, error) {
	containers, err := m.ListContainers(ctx, map[string]string{LabelTaskID: taskID})
	if err != nil {
		return nil, err
	}

	if len(containers) == 0 {
		return nil, &ContainerNotFoundError{ContainerID: "task:" + taskID}
	}

	return containers[0], nil
}

// GetContainersByProject finds all containers for a project.
func (m *Manager) GetContainersByProject(ctx context.Context, projectID string) ([]*Container, error) {
	return m.ListContainers(ctx, map[string]string{LabelProjectID: projectID})
}

// GetContainersByRole finds all containers for a role within a project.
func (m *Manager) GetContainersByRole(ctx context.Context, projectID, role string) ([]*Container, error) {
	return m.ListContainers(ctx, map[string]string{
		LabelProjectID: projectID,
		LabelRole:      role,
	})
}

// WaitForExit waits for a container to exit and returns its exit code.
// Returns an error if the timeout is reached.
func (m *Manager) WaitForExit(ctx context.Context, containerID string, timeout time.Duration) (int, error) {
	ctx, cancel := contextWithOptionalTimeout(ctx, timeout)
	defer cancel()

	// Use podman wait to wait for container exit
	args := []string{"wait", containerID}
	m.logger.Info().
		Str("container_id", containerID).
		Dur("timeout", timeout).
		Msg("waiting for podman container exit")

	output, err := m.podman(ctx, args...)
	for i := 1; i < waitTries && err != nil && m.waitEndedEarly(ctx, containerID, output); i++ {
		m.logger.Warn().Err(err).Str("container_id", containerID).
			Msg("podman wait ended while its container still runs; waiting again")
		output, err = m.podman(ctx, args...)
	}
	if m.endedByServiceStop(ctx, output, err) {
		m.logger.Warn().Str("container_id", containerID).Str("output", strings.TrimSpace(string(output))).
			Msg("the service stop ended this container; its step is interrupted, not failed")
		if code, noCode := strconv.Atoi(strings.TrimSpace(string(output))); noCode == nil {
			m.noteContainerExit(ctx, containerID, code)
		}
		return -1, ErrServiceStopping
	}
	if err != nil {
		// podman wait exits with the container's own exit code, so a non-zero
		// status is expected when the container fails. Try to parse the output
		// as the container's exit code before treating this as a podman error.
		if exitCode, parseErr := strconv.Atoi(strings.TrimSpace(string(output))); parseErr == nil {
			m.logger.Info().
				Str("container_id", containerID).
				Int("exit_code", exitCode).
				Msg("podman container exited with non-zero code")
			// The non-zero path is where a memory kill arrives. The verdict
			// comes from the kernel via inspect, not from the exit code —
			// see noteOOMKill.
			m.noteContainerExit(ctx, containerID, exitCode)
			return exitCode, nil
		}
		// When ctx is done, the os/exec layer SIGKILLs the podman wait
		// subprocess and CombinedOutput reports "signal: killed" — which
		// the executor's shouldRetry can't distinguish from a transient
		// container failure, so it wastes a within-execution retry that
		// eats the workflow's wall-clock budget (observed 2026-05-15 on
		// ibkr-trader: strategist hit its 6m step timeout, retry ate the
		// remaining wall-clock, every task-level attempt collapsed the
		// same way). Surfacing ctx.Err() first preserves
		// context.DeadlineExceeded / context.Canceled in the error chain,
		// which shouldRetry already checks for FIRST — within-execution
		// retry skipped, task-level retry gets a fresh wall-clock budget.
		if ctxErr := ctx.Err(); ctxErr != nil {
			// A cancelled caller (operator cancel, shutdown, lost lease) is
			// not a timeout: its own message and counter label (LLD 08 §8,
			// amended 2026-10-12; an operator cancel one minute into a 30m
			// step read "timed out after 30m0s"). The chain still wraps
			// ctxErr either way, so shouldRetry is unchanged.
			if errors.Is(ctxErr, context.Canceled) {
				m.recordPodmanError("wait_cancelled")
				m.logger.Info().
					Err(ctxErr).
					Str("container_id", containerID).
					Dur("timeout", timeout).
					Str("subprocess_error", err.Error()).
					Msg("podman wait cancelled by its caller — surfacing context error")
				return -1, fmt.Errorf("podman wait cancelled before the %s timeout: %w", timeout, ctxErr)
			}
			m.recordPodmanError("wait_timeout")
			m.logger.Warn().
				Err(ctxErr).
				Str("container_id", containerID).
				Dur("timeout", timeout).
				Str("subprocess_error", err.Error()).
				Msg("podman wait timed out — surfacing context error")
			return -1, fmt.Errorf("podman wait timed out after %s: %w", timeout, ctxErr)
		}
		m.recordPodmanError("wait")
		m.logger.Error().
			Err(err).
			Str("container_id", containerID).
			Str("output", strings.TrimSpace(string(output))).
			Msg("podman wait failed")
		return -1, fmt.Errorf("podman wait failed: %w", err)
	}

	// podman wait returns the exit code on stdout
	exitCode, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil {
		m.logger.Error().
			Err(err).
			Str("container_id", containerID).
			Str("output", strings.TrimSpace(string(output))).
			Msg("failed to parse podman wait output")
		return -1, fmt.Errorf("failed to parse podman wait output: %w", err)
	}

	m.logger.Info().
		Str("container_id", containerID).
		Int("exit_code", exitCode).
		Msg("podman container exited")

	m.noteContainerExit(ctx, containerID, exitCode)
	return exitCode, nil
}

// waitTries bounds how often WaitForExit starts `podman wait` for one container.
const waitTries = 3

// waitEndedEarly reports whether a failed `podman wait` says nothing about the
// container, which still runs: when the service stops, systemd ends every
// process of it, also the wait, seconds before the executor pauses its runs
// (GitHub #1688).
func (m *Manager) waitEndedEarly(ctx context.Context, containerID string, output []byte) bool {
	if _, err := strconv.Atoi(strings.TrimSpace(string(output))); err == nil || ctx.Err() != nil {
		return false
	}
	c, err := m.InspectContainer(ctx, containerID)
	return err == nil && c.Status == StatusRunning
}

// BeginShutdown says that the service is stopping. From here a container that
// ends badly was ended by the stop: systemd signals every process of the
// service, and a rootless container's conmon is one of them (GitHub #1688).
func (m *Manager) BeginShutdown() { m.stopping.Store(true) }

// ErrServiceStopping is WaitForExit's answer for a container that the stop of
// the service ended.
var ErrServiceStopping = errors.New("the service is stopping and ended this container")

// stopNotice is how long a wait that a signal may have ended waits for
// BeginShutdown: the daemon, the wait and conmon get the stop's signal at once,
// in no order.
const stopNotice = time.Second

// endedByServiceStop reports whether the service stop, and not the agent,
// ended the container behind this result of `podman wait`.
func (m *Manager) endedByServiceStop(ctx context.Context, output []byte, err error) bool {
	code, noCode := strconv.Atoi(strings.TrimSpace(string(output)))
	if (noCode == nil && code == 0) || (noCode != nil && err == nil) {
		return false
	}
	if noCode != nil || code > 128 { // above 128: ended by a signal, or a lost conmon (255)
		for end := time.Now().Add(stopNotice); !m.stopping.Load() && ctx.Err() == nil && time.Now().Before(end); {
			time.Sleep(20 * time.Millisecond)
		}
	}
	return m.stopping.Load() && ctx.Err() == nil
}

// noteContainerExit reads the kernel's OOM verdict for a container that has
// exited and records it.
//
// Inspects only on a NON-ZERO exit: a clean exit cannot have been OOM-killed,
// and an inspect on every container exit would add a podman fork to the hot
// path to answer a question whose answer is almost always no.
//
// A failed inspect loses the verdict, not the container: the count is dropped
// rather than guessed, because a guess here is exactly the exit-code inference
// this replaced. A missing ROLE, by contrast, still counts — losing the kill is
// worse than losing its attribution.
//
// Uses a context detached from the caller's. WaitForExit's own ctx may carry
// the step timeout, and on that path it is already cancelled when the
// container's exit is observed, so an inspect on it would fail every time and
// silently drop the verdict on the path most likely to coincide with memory
// pressure (review-20260921-bfb8 F3).
func (m *Manager) noteContainerExit(ctx context.Context, containerID string, exitCode int) {
	if exitCode == 0 {
		return
	}
	inspectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inspectOnExitTimeout)
	defer cancel()

	container, err := m.InspectContainer(inspectCtx, containerID)
	if err != nil || container == nil {
		m.logger.Debug().
			Err(err).
			Str("container_id", containerID).
			Int("exit_code", exitCode).
			Msg("could not read the OOM verdict for an exited container")
		return
	}
	m.noteOOMKill(container.OOMKilled, container.Role)
}

// inspectOnExitTimeout bounds the OOM-verdict inspect. Short, because the
// verdict is a nice-to-have on a path that has already produced its result and
// must not delay it.
const inspectOnExitTimeout = 5 * time.Second

func contextWithOptionalTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	if timeout <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, timeout)
}

// IsAvailable checks if podman is available and functional.
func (m *Manager) IsAvailable() bool {
	return m.verifyPodmanAvailable() == nil
}

// PodmanPath returns the path to the podman binary being used.
func (m *Manager) PodmanPath() string {
	return m.podmanPath
}

// Logs retrieves logs from a container.
func (m *Manager) Logs(ctx context.Context, containerID string, tail int) (string, error) {
	args := []string{"logs"}
	if tail > 0 {
		args = append(args, "--tail", strconv.Itoa(tail))
	}
	args = append(args, containerID)

	output, err := m.podman(ctx, args...)
	if err != nil {
		if strings.Contains(string(output), "no such container") {
			return "", &ContainerNotFoundError{ContainerID: containerID}
		}
		m.recordPodmanError("logs")
		return "", fmt.Errorf("podman logs failed: %w", err)
	}

	return string(output), nil
}
