// Package install materialises project dependency trees and removes old ones. It
// is run ONLY by `vornikctl deps` (project dependency provisioning design §8): the
// daemon must never fetch or install, because what would trigger it is a
// project config editable through the control plane, and the 2026-08-03 ruling
// forbids any such path from spawning a process. internal/architecture pins
// that no daemon main links this package.
//
// Everything runs INSIDE the agent image, through podman, so the tree matches
// the interpreter the agents run: the host's Python is not theirs (3.14 against
// 3.12 on the reference host, 2026-09-25).
package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/fileowner"

	"vornik.io/vornik/internal/projectdeps"
	"vornik.io/vornik/internal/spawn"
	"vornik.io/vornik/internal/textutil"
)

// Runner runs one program and returns its combined output. The seam every
// podman call goes through, so tests need no podman.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// Fetcher populates dir, a STAGING directory Materialise created, with the
// ecosystem's tree. A failure leaves the cache untouched.
type Fetcher func(ctx context.Context, dir string) error

// probeScript prints the interpreter triple: cache tag, machine, libc. Two
// images that agree on cpython-312 but differ in architecture or libc are
// different interpreters for a compiled wheel.
const probeScript = `import glob, os, platform, sys; l = platform.libc_ver(); m = glob.glob("/lib/ld-musl-*.so.1"); libc = (l[0] + "-" + l[1]) if l[0] else (("musl-" + os.path.basename(m[0])) if m else "unknown-unknown"); print(sys.implementation.cache_tag, platform.machine(), libc)`

// imageRefPattern is what an image reference may look like: registry, path,
// tag and digest characters, and it must start alphanumeric.
var imageRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@+-]*$`)

// ValidImageRef refuses an image reference podman could read as something
// else. The reference comes from a control-plane-editable config and is passed
// as a bare argument, so "--privileged" or "-v /:/host" must never reach
// podman's option parser.
func ValidImageRef(image string) error {
	if !imageRefPattern.MatchString(image) {
		return fmt.Errorf("image reference %q is not a valid image reference", image)
	}
	return nil
}

// ImageID returns the local image ID of image, or an error when the image is
// not present on this host. It never pulls: the image reference comes from a
// control-plane-editable config, so fetching whatever it names would let a
// config choose code for the operator to run (§8.1 step 2).
func ImageID(ctx context.Context, run Runner, image string) (string, error) {
	if err := ValidImageRef(image); err != nil {
		return "", err
	}
	out, err := run(ctx, "podman", "image", "inspect", "--format", "{{.Id}}", "--", image)
	if err != nil {
		return "", fmt.Errorf("image %s is not present on this host (it is never pulled): %w", image, err)
	}
	id := strings.TrimSpace(string(out))
	if id == "" {
		return "", fmt.Errorf("image %s: podman returned no image id", image)
	}
	return id, nil
}

// Probe returns image's interpreter triple, refusing an image whose python3
// does not run (a config can name any local image). memLimit is the
// container's memory bound in bytes, with no swap (spawn.MemoryLimitFlags,
// GitHub #428); 0 is unbounded.
func Probe(ctx context.Context, run Runner, image string, memLimit int64) (string, error) {
	if err := ValidImageRef(image); err != nil {
		return "", err
	}
	args := append([]string{"run", "--rm", "--pull=never", "--network=none"}, spawn.MemoryLimitFlags(memLimit)...)
	args = append(args, "--entrypoint", "python3", "--", image, "-c", probeScript)
	out, err := run(ctx, "podman", args...)
	if err != nil {
		return "", fmt.Errorf("image %s has no usable python3 (probe failed: %v): %s", image, err, tailLines(string(out), 5))
	}
	triple := strings.TrimSpace(string(out))
	if len(strings.Fields(triple)) != 3 {
		return "", fmt.Errorf("image %s: probe printed %q, not an interpreter triple", image, triple)
	}
	return triple, nil
}

// ChooseInterpreter probes every image and returns their common triple, or
// refuses naming each image and its triple: one tree serves every role
// (§5.4), so it can be right for only one interpreter.
func ChooseInterpreter(ctx context.Context, run Runner, images []string, memLimit int64) (string, error) {
	if len(images) == 0 {
		return "", errors.New("no role images to install for")
	}
	seen := map[string][]string{}
	for _, img := range images {
		triple, err := Probe(ctx, run, img, memLimit)
		if err != nil {
			return "", err
		}
		seen[triple] = append(seen[triple], img)
	}
	if len(seen) == 1 {
		for triple := range seen {
			return triple, nil
		}
	}
	parts := make([]string, 0, len(seen))
	for triple, imgs := range seen {
		parts = append(parts, fmt.Sprintf("%s → %s", strings.Join(imgs, ", "), triple))
	}
	sort.Strings(parts)
	return "", fmt.Errorf("the project's role images run different Pythons, and one dependency tree serves every role: %s", strings.Join(parts, "; "))
}

// PipFetcher installs a hash-pinned lockfile into the staging directory,
// inside image. wheelhouse "" is a connected install, on the image's default
// network (pip fetches from the index INSIDE the container); a directory is an
// air-gapped install from it, with no network at all.
//
// --only-binary=:all: means no build backend ever runs: a lockfile that needs
// an sdist is refused with pip's own message. --require-hashes WITHOUT
// --no-deps: pip then refuses any dependency the lockfile does not pin with a
// hash, so an incomplete lockfile fails loudly instead of installing a tree
// that imports half of what it needs (review-20260925-0325 F8), and pip still
// cannot install anything the file does not name. --userns=keep-id so the tree
// is the invoking user's, the daemon's user, which must mount it.
//
// Only the lockfile FILE is mounted (review F2). The caller passes a private
// copy (WriteLockfiles), never a path in the checkout.
//
// memLimit bounds the container's memory in bytes with no swap
// (spawn.MemoryLimitFlags; 0 is unbounded): the agents' own limit, resolved by
// the caller (GitHub #428, design §8.6). A pip killed at it says so.
func PipFetcher(run Runner, image, lockfilePath, wheelhouse string, memLimit int64) Fetcher {
	return func(ctx context.Context, dir string) error {
		if err := ValidImageRef(image); err != nil {
			return err
		}
		for _, src := range []string{lockfilePath, dir, wheelhouse} {
			if src == "" {
				continue
			}
			if err := validMountSource(src); err != nil {
				return err
			}
		}
		args := []string{"run", "--rm", "--pull=never", "--userns=keep-id"}
		args = append(args, spawn.MemoryLimitFlags(memLimit)...)
		if wheelhouse != "" {
			args = append(args, "--network=none", "-v", wheelhouse+":/wheels:ro,z")
		}
		args = append(args,
			// ,z: the shared SELinux label every agent mount already uses
			// (runtime/manager.go); without it an enforcing host denies the
			// container the read, as the podman integration test found.
			"-v", lockfilePath+":/lock/requirements.lock:ro,z",
			"-v", dir+":/staging:rw,z",
			"--entrypoint", "python3", "--", image, "-m", "pip", "install",
			"--require-hashes", "--only-binary=:all:",
			"--no-input", "--disable-pip-version-check",
			"--target", "/staging/"+projectdeps.SiteDir,
			"--requirement", "/lock/requirements.lock",
		)
		if wheelhouse != "" {
			args = append(args, "--no-index", "--find-links", "/wheels")
		}
		return runFetch(ctx, run, "pip install", image, memLimit, args)
	}
}

// goPublicProxy is where a connected install gets modules. GoOfflineDir is where
// an offline directory (--from) keeps them: the part of a module cache that go
// also reads as a proxy (design §8.11).
const (
	goPublicProxy = "https://proxy.golang.org"
	GoOfflineDir  = "go/cache/download"
)

// goDownloadEnv is the whole Go configuration of an install (design §8.7.2):
// modules come from the public proxy only (no "direct", so go never runs git
// or contacts a host go.mod names), nothing skips go.sum or the checksum
// database, a toolchain line downloads no compiler, and no setting saved in
// the image applies. -modcacherw because a cache of read-only directories
// could not be removed after a failed install.
func goDownloadEnv(proxy, modCache string) []string {
	return []string{
		"GOENV=off",
		"GOPROXY=" + proxy,
		"GOVCS=*:off",
		"GOSUMDB=sum.golang.org",
		"GOPRIVATE=", "GONOPROXY=", "GONOSUMDB=", "GOINSECURE=",
		"GOTOOLCHAIN=local",
		"GOWORK=off",
		"GOAUTH=off",
		"GOFLAGS=-modcacherw",
		"GOMODCACHE=" + modCache,
	}
}

// GoFetcher downloads the modules of the go.mod beside goSumPath into the
// staging directory, inside image (GitHub #81). Only those two files are
// mounted, and they are the caller's private copies (WriteLockfiles);
// "go mod download" runs no module's code. The memory bound is as for
// PipFetcher. offlineDir "" is a connected install; a directory is one that
// GoOfflineCommand filled, read with no network at all. The checksum database
// is then out of reach, so a module go.sum does not list is refused.
func GoFetcher(run Runner, image, goSumPath, offlineDir string, memLimit int64) Fetcher {
	return func(ctx context.Context, dir string) error {
		if err := ValidImageRef(image); err != nil {
			return err
		}
		goModPath := filepath.Join(filepath.Dir(goSumPath), "go.mod")
		sources := []string{goModPath, goSumPath, dir}
		proxy := goPublicProxy
		args := append([]string{"run", "--rm", "--pull=never", "--userns=keep-id"}, spawn.MemoryLimitFlags(memLimit)...)
		if offlineDir != "" {
			modules := filepath.Join(offlineDir, GoOfflineDir)
			sources = append(sources, modules)
			proxy = "file:///proxy"
			args = append(args, "--network=none", "-v", modules+":/proxy:ro,z")
		}
		for _, src := range sources {
			if err := validMountSource(src); err != nil {
				return err
			}
		}
		args = append(args,
			"-v", goModPath+":/lock/go.mod:ro,z",
			"-v", goSumPath+":/lock/go.sum:ro,z",
			"-v", dir+":/staging:rw,z",
			"--workdir", "/lock",
		)
		for _, kv := range goDownloadEnv(proxy, "/staging/"+projectdeps.GoModCacheDir) {
			args = append(args, "-e", kv)
		}
		args = append(args, "--entrypoint", "go", "--", image, "mod", "download")
		err := runFetch(ctx, run, "go mod download", image, memLimit, args)
		if err != nil && offlineDir != "" && strings.Contains(err.Error(), "sum.golang.org/lookup") {
			return fmt.Errorf("go.sum does not list every module of go.mod, and without a network no other check is possible: where there is a network, run `go mod tidy` in the project and bring the new go.sum here: %w", err)
		}
		return err
	}
}

// ChooseGo returns the first image that has a Go toolchain, and its version.
// Unlike Python's, the images need not agree: a module cache is source.
func ChooseGo(ctx context.Context, run Runner, images []string, memLimit int64) (image, version string, err error) {
	for _, img := range images {
		if err := ValidImageRef(img); err != nil {
			return "", "", err
		}
		args := append([]string{"run", "--rm", "--pull=never", "--network=none"}, spawn.MemoryLimitFlags(memLimit)...)
		args = append(args, "--entrypoint", "go", "--", img, "env", "GOVERSION")
		out, runErr := run(ctx, "podman", args...)
		if v := strings.TrimSpace(string(out)); runErr == nil && v != "" {
			return img, v, nil
		}
	}
	return "", "", fmt.Errorf("no role image has a usable Go toolchain: %s", strings.Join(images, ", "))
}

// runFetch runs one install container; what names its program in an error. A
// container killed at its memory bound says so (GitHub #428).
func runFetch(ctx context.Context, run Runner, what, image string, memLimit int64, args []string) error {
	out, err := run(ctx, "podman", args...)
	if err == nil {
		return nil
	}
	if memLimit > 0 && exitCode(err) == oomExitCode {
		return fmt.Errorf("%s in %s was killed (exit %d), most likely by its memory limit of %s "+
			"(%d bytes, runtime.agent_memory_limit, the agents' own limit): raise runtime.agent_memory_limit, "+
			"or set it to \"none\" for this install, and re-run: %w: %s",
			what, image, oomExitCode, FormatMemory(memLimit), memLimit, err, tailLines(string(out), 40))
	}
	return fmt.Errorf("%s in %s failed: %w: %s", what, image, err, tailLines(string(out), 40))
}

// oomExitCode is the status podman run exits with when the container is
// SIGKILLed, which is what the cgroup OOM killer sends. With --rm the
// container is gone before State.OOMKilled could be read, and a 137 can also
// be an external kill -9, hence "most likely" in the message (design §8.6).
const oomExitCode = 137

// FormatMemory renders an install bound for the operator: GiB at or above
// one GiB, MiB below it.
func FormatMemory(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MiB", n>>20)
}

// exitCode is err's process exit status, or -1 when it carries none.
func exitCode(err error) int {
	var ec interface{ ExitCode() int }
	if errors.As(err, &ec) {
		return ec.ExitCode()
	}
	return -1
}

// validMountSource refuses a bind-mount source podman could misread: it must
// be an absolute, clean path that does not start with "-" and carries no ":"
// or "," (the -v field separators).
func validMountSource(p string) error {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsAny(p, ":,\n") {
		return fmt.Errorf("mount source %q must be an absolute, clean path without ':' or ','", p)
	}
	return nil
}

// WriteLockfiles writes the bytes p's key was computed over into a private
// temporary directory, and returns the lockfile's path there (go.mod beside
// it for go) and a cleanup. The containers mount these copies, never the
// checkout's files: agents can write the checkout, and could swap a file for a
// link to a host file between a check and podman's mount (design §8.7.2 item 9).
func WriteLockfiles(p projectdeps.Plan) (lockfilePath string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "vornik-deps-")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	files := map[string][]byte{filepath.Base(p.LockfilePath): p.Lockfile}
	if p.Entry.Ecosystem == projectdeps.EcosystemGo {
		files["go.mod"] = p.GoMod
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	return filepath.Join(dir, filepath.Base(p.LockfilePath)), cleanup, nil
}

// WheelhouseCommand is what the operator runs on a CONNECTED host to build the
// wheelhouse for an air-gapped `deps install --from`: pip download in the same
// image, so no wheel tag has to be computed by hand. Run from a writable
// directory. Every config-derived token is shell-quoted: the command is meant
// to be pasted, and a lockfile path or image reference is config (review F4).
func WheelhouseCommand(image, lockfilePath string) string {
	return "mkdir -p wheelhouse && podman run --rm --userns=keep-id -v " + textutil.ShellQuote(lockfilePath+":/lock/requirements.lock:ro,z") +
		` -v "$PWD/wheelhouse":/wheelhouse:rw,z --entrypoint python3 -- ` + textutil.ShellQuote(image) +
		" -m pip download --require-hashes --only-binary=:all: -r /lock/requirements.lock -d /wheelhouse"
}

// GoOfflineCommand is WheelhouseCommand for Go: it downloads the modules of
// the go.mod beside goSumPath into go/ of the same directory, with the settings
// of a connected install.
func GoOfflineCommand(image, goSumPath string) string {
	goModPath := filepath.Join(filepath.Dir(goSumPath), "go.mod")
	cmd := "mkdir -p wheelhouse && podman run --rm --userns=keep-id" +
		" -v " + textutil.ShellQuote(goModPath+":/lock/go.mod:ro,z") +
		" -v " + textutil.ShellQuote(goSumPath+":/lock/go.sum:ro,z") +
		` -v "$PWD/wheelhouse":/wheelhouse:rw,z --workdir /lock`
	for _, kv := range goDownloadEnv(goPublicProxy, "/wheelhouse/go") {
		cmd += " -e " + textutil.ShellQuote(kv)
	}
	return cmd + " --entrypoint go -- " + textutil.ShellQuote(image) + " mod download"
}

// Materialise installs key into store unless it is already complete: staging
// directory, fetch, sitecustomize.py, completion marker (with meta), a pass
// making the whole tree world-readable (marker included), atomic rename. The
// tree is package code, not secrets, and the agent container reads it through
// a read-only mount whose uid may not be the host user's.
func Materialise(ctx context.Context, store *projectdeps.Store, key string, fetch Fetcher, meta projectdeps.MarkerMeta) (string, error) {
	target := store.Path(key)
	done, err := store.IsMaterialised(key)
	if err != nil {
		return "", err
	}
	if done {
		return target, nil
	}
	// Present but unmarked: not a state this code produces. Refuse and name
	// the path rather than deleting it.
	if _, statErr := os.Stat(target); statErr == nil {
		return "", fmt.Errorf("%w: %s — inspect it and remove it by hand if it is stale", projectdeps.ErrCorruptMaterialisation, target)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("stat %s: %w", target, statErr)
	}
	staging, err := stage(ctx, store, key, fetch, meta)
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	if err := store.Locked(ctx, func() error { return os.Rename(staging, target) }); err != nil {
		// Another installer of the same key won the race; its result is
		// byte-identical by construction (the key IS the content).
		if done, checkErr := store.IsMaterialised(key); checkErr == nil && done {
			return target, nil
		}
		return "", fmt.Errorf("publish %s: %w", key, err)
	}
	if err := fsyncDir(store.Root()); err != nil {
		return "", fmt.Errorf("fsync deps root after publishing %s: %w", key, err)
	}
	return target, nil
}

// stagingPrefix starts the name of a tree that is being built.
const stagingPrefix = ".staging-"

// stage builds key's complete tree in a staging directory under the store's
// root, which the caller publishes or removes. A failure leaves nothing.
func stage(ctx context.Context, store *projectdeps.Store, key string, fetch Fetcher, meta projectdeps.MarkerMeta) (staging string, err error) {
	if err := os.MkdirAll(store.Root(), 0o755); err != nil {
		return "", fmt.Errorf("create deps root %s: %w", store.Root(), err)
	}
	dir, err := os.MkdirTemp(store.Root(), stagingPrefix)
	if err != nil {
		return "", fmt.Errorf("create staging dir under %s: %w", store.Root(), err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	if err := fetch(ctx, dir); err != nil {
		return "", fmt.Errorf("install %s: %w", key, err)
	}
	if err := projectdeps.WriteSiteCustomise(dir); err != nil {
		return "", err
	}
	meta.Key = key
	if meta.Completed.IsZero() {
		meta.Completed = time.Now().UTC()
	}
	if err := writeMarker(filepath.Join(dir, projectdeps.CompletionMarker), meta); err != nil {
		return "", err
	}
	if err := makeReadable(dir); err != nil {
		return "", fmt.Errorf("make %s readable: %w", key, err)
	}
	return dir, nil
}

// ReplacedInfix marks a tree that Replace moved aside: <key>.replaced-<time>.
const ReplacedInfix = ".replaced-"

// asideTime is the time in the name of a tree that was moved aside.
const asideTime = "20060102T150405.000Z"

// Replace installs key anew and moves whatever is there aside, returning where
// ("" when nothing was). The new tree is complete before the old one is
// touched. The old one is not removed: a running step may have it mounted, and
// a mount follows the directory when it is renamed but not when it is emptied
// (design §8.12).
func Replace(ctx context.Context, store *projectdeps.Store, key string, fetch Fetcher, meta projectdeps.MarkerMeta) (previous string, err error) {
	staging, err := stage(ctx, store, key, fetch, meta)
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	// Under the lock, so that a prune cannot judge the old tree and then move
	// the new one (design §8.16.5).
	if err := store.Locked(ctx, func() error {
		previous, err = swap(store.Path(key), staging)
		return err
	}); err != nil {
		return "", fmt.Errorf("publish %s: %w", key, err)
	}
	if err := fsyncDir(store.Root()); err != nil {
		return previous, fmt.Errorf("fsync deps root after publishing %s: %w", key, err)
	}
	return previous, nil
}

// swap moves target aside, if it is there, and puts staging in its place.
func swap(target, staging string) (previous string, err error) {
	if _, err := os.Lstat(target); err == nil {
		previous = target + ReplacedInfix + time.Now().UTC().Format(asideTime)
		if err := os.Rename(target, previous); err != nil {
			return "", fmt.Errorf("move %s aside: %w", target, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.Rename(staging, target); err != nil {
		if previous != "" {
			if back := os.Rename(previous, target); back != nil {
				return "", fmt.Errorf("%w; the previous tree is at %s and could not be moved back: %v", err, previous, back)
			}
		}
		return "", err
	}
	return previous, nil
}

// writeMarker writes and fsyncs the marker (0644), then fsyncs its directory:
// a marker in the page cache can outlive a crash while its tree does not.
func writeMarker(path string, meta projectdeps.MarkerMeta) error {
	body, err := projectdeps.EncodeMarker(meta)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("write completion marker: %w", err)
	}
	if _, err := f.Write(body); err != nil {
		_ = f.Close()
		return fmt.Errorf("write completion marker: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("fsync completion marker: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close completion marker: %w", err)
	}
	return fsyncDir(filepath.Dir(path))
}

// makeReadable sets directories 0755, executable files 0755 (console
// scripts must stay runnable) and other files 0644, and REFUSES a symlink
// whose target leaves the tree: the tree is bind-mounted into agent
// containers, and an escaping link would resolve against the host
// (review-20260925-0325 F3, F6). A wheel's bytes are hash-pinned, but a
// hash pins bytes, not what they point at.
func makeReadable(dir string) error {
	return filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, lerr := os.Readlink(p)
			if lerr != nil {
				return lerr
			}
			if filepath.IsAbs(target) {
				return fmt.Errorf("%s is a symlink to the absolute path %s, which would resolve outside the mounted tree", p, target)
			}
			rel, rerr := filepath.Rel(dir, filepath.Join(filepath.Dir(p), target))
			if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("%s is a symlink to %s, which leaves the installed tree", p, target)
			}
			return nil
		case info.IsDir():
			return os.Chmod(p, 0o755)
		case info.Mode().Perm()&0o111 != 0:
			return os.Chmod(p, 0o755)
		default:
			return os.Chmod(p, 0o644)
		}
	})
}

// CheckOwner refuses when the calling user does not own the cache directory:
// a tree written by root is one the daemon's user may be unable to mount. An
// absent directory is fine; Materialise creates it as the caller.
func CheckOwner(root string) error {
	return checkOwnerUID(root, os.Geteuid())
}

func checkOwnerUID(root string, uid int) error {
	info, err := os.Stat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	owner, ok := fileowner.UID(info)
	if !ok {
		// No Unix stat (Windows, GitHub #672 stage 2): ownership cannot be
		// read, so it is refused, not waived. On Unix it always can.
		return fmt.Errorf("cannot verify the owner of %s on this platform", root)
	}
	if owner != uid {
		return fmt.Errorf("%s is owned by uid %d and this is uid %d: run `vornikctl deps` as the user that runs the daemon", root, owner, uid)
	}
	return nil
}

func fsyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	return "…\n" + strings.Join(lines[len(lines)-n:], "\n")
}
