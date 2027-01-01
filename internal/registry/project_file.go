package registry

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// ErrProjectFileUnreadable is CheckProjectFile's answer for a file that is no YAML.
var ErrProjectFileUnreadable = errors.New("cannot read which project")

// CheckProjectFile refuses to go on when the project is not defined in
// projects/<id>.yaml, the file that every editor changes and the deletion removes.
// The loader takes a project's id from inside a file, whatever the file is called:
// with the project b in a.yaml, archiving a archived b, and deleting a removed the
// file of b. With a in another file, its data was deleted and its file stayed. A
// project without any file passes: an earlier attempt removed it.
//
// see LLD § https://docs.vornik.io "R. The file must be the project's, and rows that come late"
func CheckProjectFile(configDir, projectID string) error {
	dir := filepath.Join(configDir, "projects")
	want := projectID + ".yaml"
	id, err := projectIDIn(filepath.Join(dir, want))
	switch {
	case err == nil && id == projectID:
		return nil
	case err == nil && id != "":
		return fmt.Errorf("the file projects/%s defines the project %q, not %q: nothing was changed; name each project's file after its projectId", want, id, projectID)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w projects/%s defines: %w", ErrProjectFileUnreadable, want, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") && !strings.HasSuffix(e.Name(), ".yml") {
			continue
		}
		// A file that cannot be read defines no project; the loader skips it too.
		if id, err := projectIDIn(filepath.Join(dir, e.Name())); err == nil && id == projectID {
			return fmt.Errorf("the project %q is defined in projects/%s: nothing was changed; rename the file to %s", projectID, e.Name(), want)
		}
	}
	return nil
}

// MisnamedProjectFiles names, one line each, the files of a loaded tree that define
// a project of another name (GitHub #1528). The project runs; the console and the
// API refuse to change it. examined counts the projects.
func MisnamedProjectFiles(index *TreeIndex) (lines []string, examined int) {
	if index == nil {
		return nil, 0
	}
	for _, src := range index.Sources {
		if src.Kind != "project" || src.ShadowedBy != "" {
			continue
		}
		examined++
		if want := src.ID + ".yaml"; filepath.Base(src.Path) != want {
			lines = append(lines, fmt.Sprintf("%s defines the project %q: rename it to %s, or the project cannot be changed, archived or deleted from the console", src.Path, src.ID, want))
		}
	}
	return lines, examined
}

func projectIDIn(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var p struct {
		ID string `yaml:"projectId"`
	}
	err = yaml.Unmarshal(data, &p)
	return p.ID, err
}
