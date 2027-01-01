package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/registry"
)

// A config form shows a whole file and its save writes back every field it
// showed. When the file changed after the page was opened (an assistant's
// change, a proposal, a second tab), such a save undid that change without a
// word: a step or a role added meanwhile was removed or emptied (GitHub
// #1542). So the page carries the version it was read from, and the save
// compares it under the config-write lock.

// formVersionField is the hidden field that carries the version.
const formVersionField = "base_version"

// staleFormMessage is what a refused save says. The page below it shows the
// file as it is now.
const staleFormMessage = "This file was changed after you opened the page, by another person, an assistant or another tab. Nothing was saved. The page now shows the current version: make your change again. Your browser's Back button still has the text you typed."

// fileVersion names the content of path. A missing file has a version too:
// two people who create the same file are the same fault.
func fileVersion(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "none"
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// staleForm reports whether r's form was made from another version of path.
// A form without the field (a script) is not checked. The caller holds the
// config-write lock.
func staleForm(r *http.Request, path string) bool {
	base := r.FormValue(formVersionField)
	return base != "" && base != fileVersion(path)
}

// projectOnDisk is the project as its file states it; see swarmOnDisk.
func projectOnDisk(path string, loaded *registry.Project) *registry.Project {
	raw, err := os.ReadFile(path)
	if err != nil {
		return loaded
	}
	var p registry.Project
	if yaml.Unmarshal(raw, &p) != nil {
		return loaded
	}
	p.Brief = loaded.Brief // from its own file; the page shows it beside the form
	return &p
}
