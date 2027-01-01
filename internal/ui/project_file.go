package ui

import (
	"errors"

	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/safepath"
)

// projectFilePath is the file of a project that a page may show and change. It
// refuses when the file of that name defines another project, or the project is in
// a file of another name: a save changed the other project (GitHub #1528).
func projectFilePath(configDir, projectID string) (string, error) {
	path, err := safepath.JoinUnder(configDir, "projects", projectID+".yaml")
	if err != nil {
		return "", err
	}
	// A file that is no YAML defines no project: the page opens it for the repair.
	if err := registry.CheckProjectFile(configDir, projectID); err != nil && !errors.Is(err, registry.ErrProjectFileUnreadable) {
		return "", err
	}
	return path, nil
}
