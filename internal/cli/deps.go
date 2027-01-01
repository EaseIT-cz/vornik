package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/projectdeps"
	"vornik.io/vornik/internal/projectdeps/install"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
	"vornik.io/vornik/internal/spawn"
)

// `vornikctl deps` (project dependency provisioning design §8, 2026-09-25).
// The OPERATOR installs a project's declared dependencies, inside the agent
// image, on the host that runs the agents; the daemon only mounts what is
// here. vornikctl is the one thing permitted to spawn processes (the
// 2026-08-03 ruling), and the agent image's Python is the one the agents run.

var (
	depsFrom      string
	depsReinstall bool
	depsAll       bool
	depsPrune     bool

	depsPruneApply bool
	depsPruneGrace time.Duration
)

// defaultPruneGrace is how long an old tree stays (design §8.16.2).
const defaultPruneGrace = 7 * 24 * time.Hour

var depsCmd = &cobra.Command{
	Use:   "deps",
	Short: "Install, inspect and prune project dependency trees",
}

var depsInstallCmd = &cobra.Command{
	Use:   "install <project> | --all",
	Short: "Install the dependencies that projects declare, inside their agent image",
	Long: `Install the lockfiles a project declares under dependencies: into the
dependency cache, running pip or go INSIDE the agent image its roles use. Agent
containers mount the result read-only, so they need no network for it. Run on
the host that runs the agent containers, as the user that runs the daemon; on a
multi-node deployment, on each node. Only images already present on this host
are used (never pulled): the image comes from the project's swarm config.

pip (a hash-pinned requirements file): every role must use images that agree on
one Python, since one tree serves them all. Source distributions are refused
(--only-binary=:all:), so no package build code ever runs, and a lockfile that
does not pin every dependency with a hash is refused. The install fetches from
the package index.

go (the module's go.sum, with go.mod beside it): downloads the modules from
proxy.golang.org, checked against go.sum. Private modules, replace lines with a
local path, and more than one module per project are not supported. Run the
command again whenever go.mod or go.sum changes: until then the project's steps
refuse to start.

--from <directory> installs offline, with no network at all, from a directory
filled on a connected host: Python wheels at its top, Go modules under go/. A
failed connected install prints the command that fills it. Offline, a Go module
whose hash go.sum does not list is refused.

The lock files are those of the project's checkout and, for a project whose
tasks start from origin, also those of its branch as the checkout last fetched
it. The output names the commit.

--reinstall installs every declared tree again and puts it in the place of the
one that is there. Use it when the project's roles moved to another image, or
when 'vornikctl deps status' says that an image was rebuilt with another
Python. The previous tree is moved aside, because running steps may still use
it, and the output says where. Projects with the same lock files share one tree.

--all installs what is missing for every active project that declares
dependencies. When nothing is missing it prints one line and starts no
container. A project that fails does not stop the others; the command then ends
with an error that names it. Run it on a timer to keep up with changed lock
files: the shipped units are vornik-deps.timer (quickstart) and
vornik-enterprise-deps.timer (packages), both off until you turn them on. Nobody
then reads a change to a lock file before it is downloaded.

--prune, with --all, then removes the trees that nothing needs any more, as
'vornikctl deps prune --apply' does. It also runs when an install failed: on a
full disk that is what lets the next one succeed.`,
	Args: func(_ *cobra.Command, args []string) error {
		switch {
		case depsAll && len(args) > 0:
			return errors.New("name a project or give --all, not both")
		case depsAll && depsReinstall:
			return errors.New("--reinstall needs a project: with --all, every run would add a copy of every tree")
		case depsPrune && !depsAll:
			return errors.New("--prune needs --all; to remove old trees without an install, use 'vornikctl deps prune'")
		case !depsAll && len(args) != 1:
			return errors.New("name one project, or give --all")
		}
		return nil
	},
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		ins, cache, err := loadDepsInputs(args)
		if err != nil {
			return err
		}
		if depsFrom != "" {
			abs, err := filepath.Abs(depsFrom)
			if err != nil {
				return err
			}
			for i := range ins {
				ins[i].Wheelhouse = abs
			}
		}
		if depsAll {
			install := runDepsInstallAll
			if depsPrune {
				install = cache.installAllAndPrune
			}
			return install(cmd.Context(), ins, execRunner, cmd.OutOrStdout())
		}
		ins[0].Reinstall = depsReinstall
		return runDepsInstall(cmd.Context(), ins[0], execRunner, cmd.OutOrStdout())
	},
}

var depsStatusCmd = &cobra.Command{
	Use:          "status [project]",
	Short:        "Show each project's dependency trees and whether they are installed",
	Args:         cobra.MaximumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		ins, _, err := loadDepsInputs(args)
		if err != nil {
			return err
		}
		return runDepsStatus(cmd.Context(), ins, execRunner, cmd.OutOrStdout())
	},
}

var depsPruneCmd = &cobra.Command{
	Use:   "prune",
	Short: "Preview or remove installed trees that nothing needs any more",
	Long: `Each change of a lock file adds a complete tree to the dependency cache. This
command lists the trees that nothing needs any more and their size. It deletes
nothing until you add --apply.

A tree goes when all of this holds:
  - no lock file names it: not the checkout of an active project, not the branch
    of origin its tasks start from, not the checkout of a task;
  - no install and no starting step used it within --grace (default 7 days);
  - no container on this host mounts it, running or stopped.
Copies that 'deps install --reinstall' moved aside go by the last two rules.

An archived project does not keep its trees. After you restore it, run
'vornikctl deps install' for it again.

When a project, a lock file or the list of containers cannot be read, nothing
is removed, and the command names what it could not read and ends with an
error. Entries of the cache that no install recorded are never removed; the
output names them as not examined.

Run it on the host that runs the agent containers, as the user that runs the
daemon. The timer units run it after each install, with the default grace time.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		ins, cache, err := loadDepsInputs(nil)
		if err != nil {
			return err
		}
		return runDepsPrune(cmd.Context(), cache, ins, depsPruneGrace, depsPruneApply, execRunner, cmd.OutOrStdout())
	},
}

func init() {
	depsInstallCmd.Flags().StringVar(&depsFrom, "from", "", "install offline from this directory of wheels and Go modules")
	depsInstallCmd.Flags().BoolVar(&depsReinstall, "reinstall", false, "replace trees that are already installed, for the project's current images")
	depsInstallCmd.Flags().BoolVar(&depsAll, "all", false, "install what is missing for every active project that declares dependencies")
	depsInstallCmd.Flags().BoolVar(&depsPrune, "prune", false, "with --all: afterwards remove the trees that nothing needs any more")
	depsPruneCmd.Flags().BoolVar(&depsPruneApply, "apply", false, "actually delete the trees (default: preview only)")
	depsPruneCmd.Flags().DurationVar(&depsPruneGrace, "grace", defaultPruneGrace, "keep a tree that was installed or used within this time (at least 1h)")
	depsCmd.AddCommand(depsInstallCmd, depsStatusCmd, depsPruneCmd)
	rootCmd.AddCommand(depsCmd)
}

// execRunner is the real process runner: this is vornikctl, the one place a
// process may be spawned.
func execRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// depsInstallInput is everything an install needs, resolved from the daemon's
// config and registry before any process runs.
type depsInstallInput struct {
	ProjectID   string
	ProjectRoot string
	CacheDir    string
	Entries     []projectdeps.Entry
	Upstream    projectdeps.Upstream
	// RoleImages maps each distinct role image to the roles that name it.
	RoleImages map[string][]string
	Wheelhouse string
	Reinstall  bool // replace a tree that is already there
	// MemoryLimit bounds every install container, with no swap: the agents'
	// own limit, resolved from the daemon's config by the daemon's rule
	// (GitHub #428, design §8.6). 0 is unbounded. MemoryNote says which, and
	// is printed before anything runs.
	MemoryLimit int64
	MemoryNote  string
	// Problem is why the project cannot be read, when several were asked for.
	Problem error
}

// depsMemoryLimit resolves the install containers' bound from
// runtime.agent_memory_limit with runtime.AgentMemoryLimitBytes, the rule the
// daemon applies to its agents. An unreadable host total is not fatal, as for
// the daemon: a derived limit is then unbounded, and the note says so. The
// daemon's boot-time concurrency checks are not applied: they are about
// max_concurrent_tasks agents at once, and an install is one container.
func depsMemoryLimit(raw string, concurrency int, readTotal func() (int64, error)) (int64, string, error) {
	total, totalErr := readTotal()
	if totalErr != nil {
		total = 0
	}
	limit, err := runtime.AgentMemoryLimitBytes(raw, concurrency, total)
	if err != nil {
		return 0, "", fmt.Errorf("runtime.agent_memory_limit: %w", err)
	}
	derived := strings.TrimSpace(raw) == ""
	switch {
	case limit > 0 && derived:
		return limit, fmt.Sprintf("memory limit %s, no swap (runtime.agent_memory_limit, derived from host memory and scheduler.max_concurrent_tasks)", install.FormatMemory(limit)), nil
	case limit > 0:
		return limit, fmt.Sprintf("memory limit %s, no swap (runtime.agent_memory_limit)", install.FormatMemory(limit)), nil
	case derived:
		return 0, "memory limit: none, unbounded (runtime.agent_memory_limit is unset and host memory is unreadable)", nil
	default:
		return 0, fmt.Sprintf("memory limit: none, unbounded (runtime.agent_memory_limit is %q)", strings.TrimSpace(raw)), nil
	}
}

// depsCache is the cache and what stands in the way of knowing every project
// that may need one of its trees.
type depsCache struct {
	Dir    string
	Unread []error
}

// loadDepsInputs reads the daemon's config and registry locally, the way
// `vornikctl retention` does: nothing the daemon answers decides what runs. No
// ids means every active project that declares dependencies; one that cannot be
// read then has a Problem and does not hide the others.
func loadDepsInputs(projectIDs []string) ([]depsInstallInput, depsCache, error) {
	cfg, path, err := loadConfig()
	if err != nil {
		return nil, depsCache{}, fmt.Errorf("load config: %w", err)
	}
	cacheDir := cfg.Runtime.DependencyCacheDir()
	if cacheDir == "" {
		return nil, depsCache{}, fmt.Errorf("no dependency cache: set runtime.dependency_cache_path (or runtime.project_workspace_path)")
	}
	memLimit, memNote, err := depsMemoryLimit(cfg.Runtime.AgentMemoryLimit, cfg.Scheduler.MaxConcurrentTasks, runtime.HostTotalMemory)
	if err != nil {
		return nil, depsCache{}, err
	}
	if root := cfg.Runtime.ProjectWorkspaceDir(); root != "" {
		if err := spawn.RegisterWorkspaceRoot(root); err != nil { // to read origin's lock files
			return nil, depsCache{}, err
		}
	}
	configsDir := resolveConfigsDir(path)
	if configsDir == "" {
		return nil, depsCache{}, fmt.Errorf("could not locate configs/ directory (set VORNIK_CONFIGS_DIR)")
	}
	reg := registry.New()
	reg.SetAgentModelCatalogue(cfg.AgentAdmin.ModelIDs()) // §18.6 item 2: judge agent roles as the daemon does
	// A warning can mean a project that was left out, and a tree in the cache
	// may be its: installs go on, and nothing is pruned (GitHub #1551).
	warnings, err := reg.LoadUsable(configsDir)
	if err != nil {
		return nil, depsCache{}, fmt.Errorf("load registry from %s: %w", configsDir, err)
	}
	cache := depsCache{Dir: cacheDir, Unread: warnings}
	for _, file := range reg.Rejections() {
		cache.Unread = append(cache.Unread, fmt.Errorf("the configuration file %s is refused; the registry printed the reason while loading it", file.Path))
	}
	if len(reg.ListProjects()) == 0 {
		cache.Unread = append(cache.Unread, fmt.Errorf("%s holds no project", configsDir))
	}
	all := len(projectIDs) == 0
	if all {
		for _, p := range reg.ListActiveProjects() {
			if len(p.Dependencies) > 0 {
				projectIDs = append(projectIDs, p.ID)
			}
		}
		sort.Strings(projectIDs)
	}
	out := make([]depsInstallInput, 0, len(projectIDs))
	for _, id := range projectIDs {
		project, swarm, err := reg.GetProjectWithSwarm(id)
		if err != nil {
			if !all {
				return nil, depsCache{}, fmt.Errorf("project %s: %w", id, err)
			}
			out = append(out, depsInstallInput{ProjectID: id, CacheDir: cacheDir, Problem: err})
			continue
		}
		in := depsInstallInput{
			ProjectID:   id,
			ProjectRoot: filepath.Join(cfg.Runtime.ProjectWorkspaceDir(), id),
			CacheDir:    cacheDir,
			Entries:     project.Dependencies,
			Upstream:    project.DependencyUpstream(),
			RoleImages:  map[string][]string{},
			MemoryLimit: memLimit,
			MemoryNote:  memNote,
		}
		if swarm != nil {
			in.RoleImages = roleImagesOf(swarm)
		}
		out = append(out, in)
	}
	return out, cache, nil
}

// roleImagesOf maps each role image of a registry-loaded swarm to the roles
// that run it. The registry hands over canonical image names (EaseIT-cz
// migration design §5.2), so dependency trees are planned for the image the
// runtime actually runs.
func roleImagesOf(swarm *registry.Swarm) map[string][]string {
	out := map[string][]string{}
	for _, role := range swarm.Roles {
		if role.Runtime.Image != "" {
			out[role.Runtime.Image] = append(out[role.Runtime.Image], role.Name)
		}
	}
	return out
}

func sortedImages(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for img := range m {
		out = append(out, img)
	}
	sort.Strings(out)
	return out
}

func runDepsInstall(ctx context.Context, in depsInstallInput, run install.Runner, out io.Writer) error {
	if len(in.Entries) == 0 {
		_, _ = fmt.Fprintf(out, "project %s declares no dependencies; nothing to install\n", in.ProjectID)
		return nil
	}
	if err := install.CheckOwner(in.CacheDir); err != nil {
		return err
	}
	images := sortedImages(in.RoleImages)
	if len(images) == 0 {
		return fmt.Errorf("project %s: no role declares an image to install for", in.ProjectID)
	}
	// Every image is confirmed LOCAL, and shown, before anything runs in one:
	// the references come from a control-plane-editable config.
	ids := map[string]string{}
	for _, img := range images {
		id, err := install.ImageID(ctx, run, img)
		if err != nil {
			return err
		}
		ids[img] = id
		_, _ = fmt.Fprintf(out, "image %s  %s  (roles: %s)\n", img, id, strings.Join(in.RoleImages[img], ", "))
	}
	// The bound every install container runs under (GitHub #428, design
	// §8.6), shown before anything runs in one.
	if in.MemoryNote != "" {
		_, _ = fmt.Fprintln(out, in.MemoryNote)
	}
	store := projectdeps.NewStore(in.CacheDir)
	for _, p := range depsPlans(ctx, in, store, out) {
		if p.Problem != nil {
			return fmt.Errorf("%s: %w", p.Entry.Lockfile, p.Problem)
		}
		if p.Materialised && !in.Reinstall {
			if err := checkInstalledFor(store, p, images); err != nil {
				return err
			}
			if err := recordUse(ctx, store, p.Key); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(out, "already installed  %s  %s  for %s\n", p.Entry.Lockfile, p.Key, p.From)
			continue
		}
		meta := projectdeps.MarkerMeta{Images: images, ImageIDs: ids}
		if err := installPlan(ctx, run, in, p, store, meta, out); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "installed  %s  %s  for %s\n", p.Entry.Lockfile, p.Key, p.From)
	}
	return nil
}

// runDepsInstallAll installs what is missing for each project (design §8.15,
// GitHub #1365). It is run by a timer, so a project with nothing missing costs
// only reads, and one that fails does not stop the others.
func runDepsInstallAll(ctx context.Context, ins []depsInstallInput, run install.Runner, out io.Writer) error {
	complete := 0
	var failed []error
	for _, in := range ins {
		if depsComplete(ctx, in, out) {
			complete++
			continue
		}
		_, _ = fmt.Fprintf(out, "project %s\n", in.ProjectID)
		err := in.Problem
		if err == nil {
			err = runDepsInstall(ctx, in, run, out)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("project %s: %w", in.ProjectID, err))
		}
	}
	_, _ = fmt.Fprintf(out, "projects that declare dependencies: %d; nothing missing in %d, installed for %d, failed %d\n",
		len(ins), complete, len(ins)-complete-len(failed), len(failed))
	return errors.Join(failed...)
}

// depsComplete reports whether every tree of the project is there for its
// current images. It starts no podman.
func depsComplete(ctx context.Context, in depsInstallInput, out io.Writer) bool {
	if in.Problem != nil {
		return false
	}
	var said bytes.Buffer // an install says it again
	store := projectdeps.NewStore(in.CacheDir)
	for _, p := range depsPlans(ctx, in, store, &said) {
		if p.Problem != nil || !p.Materialised || checkInstalledFor(store, p, sortedImages(in.RoleImages)) != nil || recordUse(ctx, store, p.Key) != nil {
			return false
		}
	}
	_, _ = said.WriteTo(out)
	return true
}

// recordUse keeps a prune that is at work from removing a tree that was just
// found to be there (design §8.16.5).
func recordUse(ctx context.Context, store *projectdeps.Store, key string) error {
	if err := store.Locked(ctx, func() error { return store.Use(key) }); err != nil {
		return fmt.Errorf("record the use of %s: %w", key, err)
	}
	return nil
}

// depsPlans plans the checkout and origin's branch, and says when the branch
// could not be read.
func depsPlans(ctx context.Context, in depsInstallInput, store *projectdeps.Store, out io.Writer) []projectdeps.Plan {
	plans, unread := projectdeps.NewResolver(store, "").PlanStarts(ctx, memory.SpawnGitRunner, in.ProjectRoot, in.Entries, in.Upstream)
	if unread != nil {
		_, _ = fmt.Fprintf(out, "%s: only the checkout was read: %v\n", in.ProjectID, unread)
	}
	return plans
}

// installPlan installs one plan. The interpreter it records is Python's
// triple, which every role image must share, or the Go version of the first
// role image that has Go.
func installPlan(ctx context.Context, run install.Runner, in depsInstallInput, p projectdeps.Plan, store *projectdeps.Store, meta projectdeps.MarkerMeta, out io.Writer) error {
	image := meta.Images[0]
	var err error
	switch p.Entry.Ecosystem {
	case projectdeps.EcosystemPip:
		meta.Interpreter, err = install.ChooseInterpreter(ctx, run, meta.Images, in.MemoryLimit)
	case projectdeps.EcosystemGo:
		image, meta.Interpreter, err = install.ChooseGo(ctx, run, meta.Images, in.MemoryLimit)
	default:
		err = fmt.Errorf("%s: %s is not yet installable — pip and go are", p.Entry.Lockfile, p.Entry.Ecosystem)
	}
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "interpreter %s\n", meta.Interpreter)

	lockfile, cleanup, err := install.WriteLockfiles(p)
	if err != nil {
		return err
	}
	defer cleanup()
	fetch := install.PipFetcher(run, image, lockfile, in.Wheelhouse, in.MemoryLimit)
	offlineCommand := install.WheelhouseCommand(image, p.LockfilePath)
	if p.Entry.Ecosystem == projectdeps.EcosystemGo {
		fetch = install.GoFetcher(run, image, lockfile, in.Wheelhouse, in.MemoryLimit)
		offlineCommand = install.GoOfflineCommand(image, p.LockfilePath)
		if in.Wheelhouse != "" {
			modules := filepath.Join(in.Wheelhouse, install.GoOfflineDir)
			if info, err := os.Stat(modules); err != nil || !info.IsDir() {
				return fmt.Errorf("%s holds no Go modules (no directory %s): fill it on a connected host, with the lock file of %s:\n  %s", in.Wheelhouse, install.GoOfflineDir, p.From, offlineCommand)
			}
		}
	}
	if in.Reinstall {
		err = replaceTree(ctx, store, p.Key, fetch, meta, out)
	} else {
		_, err = install.Materialise(ctx, store, p.Key, fetch, meta)
	}
	if err != nil && in.Wheelhouse == "" {
		_, _ = fmt.Fprintf(out, "an air-gapped host can install from a directory filled on a connected one, with the lock file of %s:\n  %s\nthen: vornikctl deps install %s --from ./wheelhouse\n",
			p.From, offlineCommand, in.ProjectID)
	}
	return err
}

// replaceTree installs key again and tells what that changes for others: where
// the previous tree went, and which images it served and the new one does not
// (another project with the same lock file may run them).
func replaceTree(ctx context.Context, store *projectdeps.Store, key string, fetch install.Fetcher, meta projectdeps.MarkerMeta, out io.Writer) error {
	old, markerErr := store.ReadMarker(key)
	previous, err := install.Replace(ctx, store, key, fetch, meta)
	if previous != "" { // also when the last step failed: it was moved
		_, _ = fmt.Fprintf(out, "replaced  the previous tree is at %s: `vornikctl deps prune` removes it once nothing uses it\n", previous)
	}
	if err != nil {
		return err
	}
	if previous != "" && markerErr != nil {
		_, _ = fmt.Fprintf(out, "the previous tree does not say which images it served: %v\n", markerErr)
	}
	for _, img := range old.Images {
		if !meta.ListsImage(img) {
			_, _ = fmt.Fprintf(out, "no longer installed for %s: a step that runs it with the same lock file, in any project, refuses to start\n", img)
		}
	}
	return nil
}

// checkInstalledFor refuses an existing tree that was installed for images
// other than the project's current ones. The key does not include the image,
// so the tree is never replaced silently: the operator asks for it with
// --reinstall.
func checkInstalledFor(store *projectdeps.Store, p projectdeps.Plan, images []string) error {
	meta, err := store.ReadMarker(p.Key)
	if err != nil {
		return err
	}
	for _, img := range images {
		if !meta.ListsImage(img) {
			return fmt.Errorf("%s is installed for %v, not for %s: re-run with --reinstall to replace it with a tree for the current images (a project that still runs the others loses it)",
				p.Key, meta.Images, img)
		}
	}
	return nil
}

func runDepsStatus(ctx context.Context, ins []depsInstallInput, run install.Runner, out io.Writer) error {
	if len(ins) == 0 {
		_, _ = fmt.Fprintln(out, "no project declares dependencies")
		return nil
	}
	// One cache serves every project. Copies that --reinstall moved aside use
	// its disk until a prune removes them (design §8.16).
	if kept, _ := filepath.Glob(filepath.Join(ins[0].CacheDir, "*"+install.ReplacedInfix+"*")); len(kept) > 0 {
		_, _ = fmt.Fprintf(out, "%d replaced tree(s) still on disk; `vornikctl deps prune` removes them once nothing uses them:\n  %s\n", len(kept), strings.Join(kept, "\n  "))
	}
	for _, in := range ins {
		if in.Problem != nil {
			_, _ = fmt.Fprintf(out, "%s  BROKEN: %v\n", in.ProjectID, in.Problem)
			continue
		}
		store := projectdeps.NewStore(in.CacheDir)
		for _, p := range depsPlans(ctx, in, store, out) {
			switch {
			case p.Problem != nil:
				_, _ = fmt.Fprintf(out, "%s  %s  BROKEN: %v\n", in.ProjectID, p.Entry.Lockfile, p.Problem)
			case !p.Materialised:
				_, _ = fmt.Fprintf(out, "%s  %s  not installed (%s, for %s): vornikctl deps install %s\n", in.ProjectID, p.Entry.Lockfile, p.Key, p.From, in.ProjectID)
			default:
				meta, err := store.ReadMarker(p.Key)
				if err != nil {
					_, _ = fmt.Fprintf(out, "%s  %s  installed, marker unreadable: %v\n", in.ProjectID, p.Entry.Lockfile, err)
					continue
				}
				_, _ = fmt.Fprintf(out, "%s  %s  installed (%s, for %s) for %s\n", in.ProjectID, p.Entry.Lockfile, p.Key, p.From, meta.Interpreter)
				for _, img := range meta.Images {
					note := ""
					if now, err := install.ImageID(ctx, run, img); err != nil {
						note = "  (not present on this host)"
					} else if now != meta.ImageIDs[img] {
						note = fmt.Sprintf("  (image changed since install: now %s; if its Python changed: vornikctl deps install %s --reinstall)", now, in.ProjectID)
					}
					_, _ = fmt.Fprintf(out, "    %s  %s%s\n", img, meta.ImageIDs[img], note)
				}
			}
		}
	}
	return nil
}
