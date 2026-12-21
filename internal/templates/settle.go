package templates

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Settlement is what a create from a template comes to after the reload
// (GitHub #1215; registry design §13). Code empty means the project was
// created; Pending names a blocked or deferred activation, the files kept.
type Settlement struct {
	Code       string // "", "TEMPLATE_PROJECT_UNRESOLVED" or "CONFIG_DOES_NOT_LOAD"
	Message    string
	Pending    string
	NotRemoved []string
}

// Refused reports whether the create was refused.
func (s Settlement) Refused() bool { return s.Code != "" }

// Settle decides a create from a template after its files were written with
// WriteRenderedFilesExclusive, in the order of registry design §13. The API
// handler and the console's form both call it, so the two cannot disagree.
//
// reload reloads the configuration: a non-empty pending means the activation
// is blocked or deferred (checked first); an error means it failed. resolve
// reports whether projectID resolves in the live registry.
func Settle(configsDir, projectID string, written []string, reload func() (pending string, err error), resolve func(projectID string) error) Settlement {
	pending, err := reload()
	if pending != "" {
		return Settlement{Pending: pending}
	}
	if err != nil {
		notRemoved := removeWritten(configsDir, written)
		againPending, again := reload()
		switch {
		case againPending != "":
			// A block that arrived between the two reloads: the cause cannot
			// be told (code review 03d9 M1).
			return refused("CONFIG_DOES_NOT_LOAD",
				"the configuration did not load with this template's files ("+err.Error()+
					"), and whether they caused it cannot be told: the next reload is blocked ("+againPending+"). Create the project again when it clears", notRemoved)
		case again == nil:
			return refused("TEMPLATE_PROJECT_UNRESOLVED",
				"the configuration does not load with this template's files: "+err.Error(), notRemoved)
		default:
			return refused("CONFIG_DOES_NOT_LOAD",
				"the configuration does not load, and this is not caused by this template: "+again.Error()+
					". Fix it, then create the project again", notRemoved)
		}
	}
	if resolve == nil || projectID == "" {
		return Settlement{}
	}
	if rerr := resolve(projectID); rerr != nil {
		notRemoved := removeWritten(configsDir, written)
		_, _ = reload() // drop what was registered; its outcome changes nothing here
		return refused("TEMPLATE_PROJECT_UNRESOLVED",
			"the new project does not resolve: "+rerr.Error(), notRemoved)
	}
	return Settlement{}
}

func refused(code, message string, notRemoved []string) Settlement {
	if len(notRemoved) > 0 {
		message += ". These files could not be removed, so the project may exist: " + strings.Join(notRemoved, ", ")
	}
	return Settlement{Code: code, Message: message, NotRemoved: notRemoved}
}

// removeWritten removes exactly the files a create wrote, best effort, and
// returns the ones it could not remove.
func removeWritten(configsDir string, written []string) []string {
	var left []string
	for _, rel := range written {
		if err := os.Remove(filepath.Join(configsDir, rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
			left = append(left, rel)
		}
	}
	return left
}
