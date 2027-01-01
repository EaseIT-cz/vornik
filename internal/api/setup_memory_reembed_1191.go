package api

import (
	"context"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/onboarding"
)

// EmbeddedProjects lists the projects whose stored notes hold vectors.
type EmbeddedProjects func(context.Context) ([]string, error)

// WithSetupEmbeddedProjects wires the list behind the memory step's re-embed
// notice (GitHub #1191).
func WithSetupEmbeddedProjects(list EmbeddedProjects) ServerOption {
	return func(s *Server) { s.setupEmbeddedProjects = list }
}

// How a reader gets the notes re-embedded: the setup page's reader has the
// machine, a managed instance's owner has not.
const (
	reembedCommand     = "vornikctl memory reembed --project <id>. A paid provider charges for it. It renews notes, not the names in the knowledge graph."
	ReembedYourself    = "After Vornik restarts, run this for each project on the machine Vornik runs on: " + reembedCommand
	ReembedAskOperator = "After the restart, ask your operator to run this for each project: " + reembedCommand
)

// EmbeddingWidthToSave returns the dimension and the memory.embedding_shorten
// to save after a check. A check that learned nothing about shortening (the
// provider was down, or the column's width is not known) keeps what content, the
// config file, says for the same model: a typed width replaces the saved one
// only when it was checked against the column.
func EmbeddingWidthToSave(content []byte, model string, typed int, res onboarding.MemoryValidationResult) (dimension int, shorten bool) {
	if !res.EmbeddingOK || res.ColumnWidth == 0 {
		var saved struct {
			Memory struct {
				Model     string `yaml:"embedding_model"`
				Dimension int    `yaml:"embedding_dimension"`
				Shorten   bool   `yaml:"embedding_shorten"`
			} `yaml:"memory"`
		}
		// A value yaml cannot read as its type stays zero; the others are read.
		_ = yaml.Unmarshal(content, &saved)
		if saved.Memory.Shorten && saved.Memory.Model == model {
			if typed == 0 || res.ColumnWidth == 0 {
				typed = saved.Memory.Dimension
			}
			return typed, true
		}
	}
	if typed == 0 || (res.EmbeddingOK && !hasMemoryFailure(res, onboarding.FailureEmbeddingWidthUnchecked)) {
		typed = res.ReturnedDimension
	}
	return typed, res.Shortened
}

// ReembedNotice says which projects still hold the previous model's vectors
// after a save, and the command that renews them, or "" when there is nothing
// to say. It starts nothing: re-embedding costs money at a paid provider. It
// comes after the restart, because the running daemon embeds with the old
// model. how is ReembedYourself or ReembedAskOperator.
func ReembedNotice(ctx context.Context, list EmbeddedProjects, runningModel, savedModel, how string) string {
	if list == nil || strings.TrimSpace(runningModel) == strings.TrimSpace(savedModel) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	projects, err := list(ctx)
	switch {
	case err != nil:
		return "The embedding model changed. Whether stored notes hold the previous model's vectors could not be checked; search by meaning does not work well on notes that do. " + how
	case len(projects) == 0:
		return ""
	}
	return "The embedding model changed. Search by meaning does not work well on the notes already stored in these projects: " + strings.Join(projects, ", ") + ". " + how
}
