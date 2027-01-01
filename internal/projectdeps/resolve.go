package projectdeps

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Plan is what one manifest entry resolves to before anything is fetched: the
// key it needs, whether that key is already materialised, and the reason it
// cannot be used if it cannot.
//
// The doctor check and the mount path compute the SAME plan. That is the
// point of the type: a doctor that answered "is this project's cache ready"
// by a different route than the mount uses would eventually answer it for a
// key the mount never asks for.
type Plan struct {
	Entry        Entry
	Key          string
	LockfilePath string
	// Lockfile and GoMod are the bytes Key was computed over; GoMod is set for
	// go only. The installer uses these, not the files, so a tree always
	// matches its key even if the checkout changes meanwhile.
	Lockfile     []byte
	GoMod        []byte
	Materialised bool
	// Problem is non-nil when the entry cannot produce a mount at all —
	// an unreadable or un-keyable lockfile. It is NOT "the fetch has not
	// happened yet", which is Materialised=false with a nil Problem.
	Problem error
	// From says where the lock file was read: "the checkout", or
	// "origin/main at 8aee7fc02".
	From string
}

// Mount returns the mount this plan produces. Only meaningful once the key is
// materialised.
func (p Plan) Mount(store *Store) Mount {
	return Mount{Ecosystem: p.Entry.Ecosystem, HostPath: store.Path(p.Key)}
}

// Resolver turns a project's manifest into plans and then into mounts.
type Resolver struct {
	store    *Store
	platform string
}

// NewResolver returns a Resolver over store. An empty platform uses the
// daemon's own GOOS/GOARCH, which is the materialising host — and the
// materialising host is the one whose wheels the container will import.
func NewResolver(store *Store, platform string) *Resolver {
	if platform == "" {
		platform = Platform()
	}
	return &Resolver{store: store, platform: platform}
}

// Store is the resolver's cache.
func (r *Resolver) Store() *Store { return r.store }

// Plan reads each entry's lockfile from projectRoot and reports what it
// resolves to. It never fetches and never writes, so it is safe to call from a
// doctor check on a live deployment.
func (r *Resolver) Plan(projectRoot string, entries []Entry) []Plan {
	return r.plan(projectRoot, entries, "the checkout", func(path string) ([]byte, error) {
		return readProjectFile(projectRoot, path)
	})
}

func (r *Resolver) plan(projectRoot string, entries []Entry, from string, read func(path string) ([]byte, error)) []Plan {
	plans := make([]Plan, 0, len(entries))
	for _, e := range entries {
		p := Plan{Entry: e, From: from}

		lockPath, err := resolveLockfilePath(projectRoot, e.Lockfile)
		if err != nil {
			p.Problem = err
			plans = append(plans, p)
			continue
		}
		p.LockfilePath = lockPath

		content, err := read(p.LockfilePath)
		if err != nil {
			// A manifest naming a lockfile the project does not have is
			// a config error, and it must read as one rather than as an
			// empty dependency set.
			p.Problem = fmt.Errorf("read lockfile: %w", err)
			plans = append(plans, p)
			continue
		}
		p.Lockfile = content
		switch e.Ecosystem {
		case EcosystemPip:
			err = RequireHashPinned(p.LockfilePath, content)
		case EcosystemGo:
			if p.GoMod, err = read(filepath.Join(filepath.Dir(p.LockfilePath), "go.mod")); err != nil {
				err = fmt.Errorf("read go.mod: %w", err)
			}
			content = goKeyContent(p.GoMod, content)
		}
		if err != nil {
			p.Problem = err
			plans = append(plans, p)
			continue
		}

		p.Key = CacheKey(e.Ecosystem, content, r.platform)
		done, err := r.store.IsMaterialised(p.Key)
		if err != nil {
			p.Problem = err
			plans = append(plans, p)
			continue
		}
		p.Materialised = done
		plans = append(plans, p)
	}
	return plans
}

// goKeyContent is what a Go module's cache key covers: go.mod, which selects
// the versions, and go.sum, which pins their content (design §8.7). go.mod's
// length in front keeps bytes from moving between the two unnoticed.
func goKeyContent(goMod, goSum []byte) []byte {
	return append(fmt.Appendf(nil, "go.mod %d\n%s", len(goMod), goMod), goSum...)
}

// maxProjectFileBytes caps a lockfile or a go.mod. This repository's go.sum is
// under 1 MiB.
const maxProjectFileBytes = 16 << 20

// readProjectFile reads a regular file of the project. Agents can write the
// checkout, and the daemon reads these files before every step, so the open
// itself refuses a symbolic link that leaves the root (a host file would reach
// an install container that has a network), it does not wait on a pipe, and the
// read is capped (design §8.7.2 item 9). Every check is on the opened file:
// nothing can be swapped in between.
func readProjectFile(projectRoot, path string) ([]byte, error) {
	rel, err := filepath.Rel(projectRoot, path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(projectRoot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	content, err := io.ReadAll(io.LimitReader(f, maxProjectFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) > maxProjectFileBytes {
		return nil, fmt.Errorf("%s is larger than %d MiB", path, maxProjectFileBytes>>20)
	}
	return content, nil
}

// ErrNotInstalled means a declared dependency set has no complete tree in the
// cache. The daemon never installs (design §8): the remedy is the operator's.
var ErrNotInstalled = errors.New("project dependencies are not installed")

// ErrInstalledForOtherImage means the tree exists but was installed for images
// that do not include this step's role image, so its compiled wheels may not
// import under that image's interpreter.
var ErrInstalledForOtherImage = errors.New("project dependencies were installed for other images")

// Mounts returns the mounts for plans, READ-ONLY: it never fetches (design
// §8.2, replacing Ensure, which fetched). It refuses the WHOLE set on the
// first plan that cannot serve image, rather than mounting the part that
// works: a partial environment surfaces as an ordinary ImportError that reads
// like the code's fault rather than the provisioner's (§7a item 3).
func (r *Resolver) Mounts(project string, plans []Plan, image string) ([]Mount, error) {
	mounts := make([]Mount, 0, len(plans))
	for _, p := range plans {
		if p.Problem != nil {
			return nil, fmt.Errorf("dependency %s: %w", p.Entry.Ecosystem, p.Problem)
		}
		if p.Entry.Ecosystem == EcosystemNPM {
			return nil, fmt.Errorf("dependency %s: not yet materialisable — pip and go are", p.Entry.Ecosystem)
		}
		if !p.Materialised {
			return nil, fmt.Errorf("%w: %s (%s) — run `vornikctl deps install %s` on this host (if it reports only other keys, this task's own work changed the lock file, and that change must land first)", ErrNotInstalled, p.Entry.Lockfile, p.Key, project)
		}
		meta, err := r.store.ReadMarker(p.Key)
		if err != nil {
			return nil, fmt.Errorf("dependency %s: %w", p.Key, err)
		}
		if !meta.ListsImage(image) {
			return nil, fmt.Errorf("%w: %s was installed for %v, this step runs %s — run `vornikctl deps install %s`",
				ErrInstalledForOtherImage, p.Key, meta.Images, image, project)
		}
		m := p.Mount(r.store)
		if p.Entry.Ecosystem == EcosystemPip {
			m.ImageID = meta.ImageIDs[image]
		}
		mounts = append(mounts, m)
	}
	if len(mounts) == 0 {
		// No manifest, no mounts, and therefore no env injection. Nil
		// rather than an empty slice so a caller cannot accidentally
		// inject an empty PYTHONPATH.
		return nil, nil
	}
	return mounts, nil
}

// resolveLockfilePath joins a manifest's lockfile path to the project root and
// refuses anything that leaves it.
//
// Validate refuses a traversing path at registry load, so this is the SECOND
// check — deliberately, because Plan must not depend on having been called
// only on validated input. filepath.Join cleans AFTER joining, so
// Join(root, "../../../etc/passwd") resolves outside the root without the
// caller doing anything visibly wrong; a test caught exactly that here.
func resolveLockfilePath(projectRoot, lockfile string) (string, error) {
	if lockfile == "" {
		return "", fmt.Errorf("no lockfile declared")
	}
	if filepath.IsAbs(lockfile) {
		return "", fmt.Errorf("lockfile %q must be relative to the project root", lockfile)
	}
	joined := filepath.Join(projectRoot, lockfile)
	rel, err := filepath.Rel(projectRoot, joined)
	if err != nil {
		return "", fmt.Errorf("resolve lockfile %q: %w", lockfile, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("lockfile %q escapes the project tree", lockfile)
	}
	return joined, nil
}
