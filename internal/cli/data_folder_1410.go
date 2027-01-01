package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"vornik.io/vornik/internal/archiveutil"
	"vornik.io/vornik/internal/fileowner"
)

// restoreEUID and restoreLchown are seams: no test runs as root.
var (
	restoreEUID   = os.Geteuid
	restoreLchown = (*os.Root).Lchown
)

// dataFolder is storage.artifacts_path or runtime.project_workspace_path as
// backup and restore reach it. On a package install both commands run as root,
// while the service user owns the folders and may own the config that names
// them. So root goes to the folder only through the last directory that no
// other user can replace, and stays inside that one (GitHub #1410;
// https://docs.vornik.io §4.4).
type dataFolder struct {
	path string
	base *os.Root // nil when the command does not run as root
	rel  string   // the folder, from base
}

// openDataFolder changes nothing, so a restore can refuse before it touches
// the database.
func openDataFolder(path, configPath string) (*dataFolder, error) {
	if restoreEUID() != 0 {
		return &dataFolder{path: path}, nil
	}
	base, rel, owner, err := rootsLastFolder(path)
	if err != nil {
		return nil, err
	}
	switch configOwner, err := ownerOfConfig(configPath); {
	case err != nil:
		return nil, err
	case configOwner != 0 && configOwner != owner:
		return nil, fmt.Errorf("%s names %s, but that config file belongs to uid %d and the folder does not (uid %d owns %s): "+
			"as root this command uses only folders of the user who can change the config. "+
			"Make the folder for that user, or give the config file to root", configPath, path, configOwner, owner, base)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	return &dataFolder{path: path, base: root, rel: rel}, nil
}

func (d *dataFolder) close() {
	if d != nil && d.base != nil {
		_ = d.base.Close()
	}
}

// open opens the folder itself. A link below base may lead elsewhere in base,
// and not out of it.
func (d *dataFolder) open() (*os.Root, error) {
	folder, err := d.base.OpenRoot(d.rel)
	if err != nil {
		return nil, fmt.Errorf("open %s without leaving %s (a link out of a folder that another user owns is not followed as root; name the real folder in the config): %w", d.path, d.base.Name(), err)
	}
	return folder, nil
}

// copyTo copies the folder into dst, a directory of the command's own.
func (d *dataFolder) copyTo(dst string) error {
	if d.base == nil {
		return copyDir(d.path, dst)
	}
	from, err := d.open()
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	to, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer func() { _ = to.Close() }()
	return archiveutil.CopyRoot(from, to, nil)
}

// restoreFrom copies src, a directory of the command's own, into the folder.
// As root it gives the folder and everything copied to the owner of the
// folder's parent. On a package install that is /var/lib/vornik, the service
// user's, so the daemon can write what was restored (GitHub #706,
// enterprise-packaging-design.md amendment 2026-11-14). The owner is changed in
// the folder that the copy has open, so a link an agent left there leads
// neither step elsewhere (#1405). Run as another user, it changes no owner.
func (d *dataFolder) restoreFrom(src string) error {
	if d.base == nil {
		return copyDir(src, d.path)
	}
	parent := filepath.Dir(d.rel) // base's own owner when the folder is base
	if err := d.base.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("make the parent of %s: %w", d.path, err)
	}
	info, err := d.base.Stat(parent)
	if err != nil {
		return fmt.Errorf("owner of the parent of %s: %w", d.path, err)
	}
	uid, gid, ok := fileowner.Owner(info)
	if !ok {
		return fmt.Errorf("owner of the parent of %s: no uid on this platform; nothing was copied", d.path)
	}
	if _, err := d.base.Stat(d.rel); errors.Is(err, fs.ErrNotExist) {
		if err := d.base.MkdirAll(d.rel, 0o700); err != nil {
			return fmt.Errorf("make %s: %w", d.path, err)
		}
	}
	to, err := d.open()
	if err != nil {
		return err
	}
	defer func() { _ = to.Close() }()
	from, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	return archiveutil.CopyRoot(from, to, func(dir *os.Root, name string) error {
		if err := restoreLchown(dir, name, uid, gid); err != nil {
			return fmt.Errorf("give %s to %d:%d: %w", filepath.Join(dir.Name(), name), uid, gid, err)
		}
		return nil
	})
}

// rootsLastFolder walks path from / and stops at the first directory in which
// a user other than root can replace an entry: root alone decides what stands
// at that name, and nothing below it is certain. It returns that directory,
// the rest of path and the directory's owner. When every directory that exists
// is root's alone, it returns / and owner 0. A sticky directory of root's, such
// as /tmp, counts as root's: nobody can replace another user's entry there.
// Root's own links on the way are followed; another user's is refused.
func rootsLastFolder(path string) (base, rel string, owner int, err error) {
	path, err = filepath.Abs(path)
	if err != nil {
		return "", "", 0, err
	}
	for range 40 { // as many links as the kernel follows
		target, base, owner, err := lastFolderOrLink(path)
		if err != nil {
			return "", "", 0, err
		}
		if target != "" {
			path = target
			continue
		}
		rel, err := filepath.Rel(base, path)
		return base, rel, owner, err
	}
	return "", "", 0, fmt.Errorf("%s: too many links", path)
}

// lastFolderOrLink is one walk of rootsLastFolder. target is the path to walk
// next, when the walk met a link of root's.
func lastFolderOrLink(path string) (target, base string, owner int, err error) {
	at := "/"
	rest := strings.Split(strings.Trim(path, "/"), "/")
	for {
		info, err := os.Lstat(at)
		if errors.Is(err, fs.ErrNotExist) {
			return "", "/", 0, nil
		}
		if err != nil {
			return "", "", 0, err
		}
		uid, ok := fileowner.UID(info)
		if !ok {
			return "", "", 0, fmt.Errorf("owner of %s: no uid on this platform", at)
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			if uid != 0 {
				return "", "", 0, fmt.Errorf("%s is a link that uid %d made: not followed as root; name the real folder in the config", at, uid)
			}
			to, err := os.Readlink(at)
			if err != nil {
				return "", "", 0, err
			}
			if !filepath.IsAbs(to) {
				to = filepath.Join(filepath.Dir(at), to)
			}
			return filepath.Join(append([]string{to}, rest...)...), "", 0, nil
		case !info.IsDir():
			return "", "", 0, fmt.Errorf("%s is not a folder", at)
		case uid != 0, info.Mode().Perm()&0o022 != 0 && info.Mode()&fs.ModeSticky == 0:
			return "", at, uid, nil
		case len(rest) == 0 || rest[0] == "":
			return "", "/", 0, nil
		}
		at, rest = filepath.Join(at, rest[0]), rest[1:]
	}
}

// ownerOfConfig is the user who can change what the config says: the owner of
// the file, or of the link that stands in its place. No config file is root's:
// the command then runs on its defaults and root's own environment.
func ownerOfConfig(configPath string) (int, error) {
	if configPath == "" {
		return 0, nil
	}
	for _, look := range []func(string) (fs.FileInfo, error){os.Lstat, os.Stat} {
		info, err := look(configPath)
		if err != nil {
			return 0, err
		}
		if uid, ok := fileowner.UID(info); !ok || uid != 0 {
			return uid, nil
		}
	}
	return 0, nil
}

// copyDataFolder copies the configured folder at path into dst for a backup.
func copyDataFolder(path, configPath, dst string) error {
	d, err := openDataFolder(path, configPath)
	if err != nil {
		return err
	}
	defer d.close()
	return d.copyTo(dst)
}

// restoreTarget opens the folder that src is restored into, or nothing when
// the archive has no src or the config names no folder.
func restoreTarget(src, path, configPath string) (*dataFolder, error) {
	if info, err := os.Stat(src); err != nil || !info.IsDir() || path == "" {
		return nil, nil
	}
	return openDataFolder(path, configPath)
}
