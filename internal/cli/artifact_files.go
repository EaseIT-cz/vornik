package cli

import (
	"context"
	"fmt"
	"os"

	"vornik.io/vornik/internal/artifacts"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/storage"
)

// openArtifactFiles opens the store that holds the artifact files, as the
// daemon does: a command that deletes a row must reach the file on S3 too
// (GitHub #1423). localDirs names a project's own attachment folders; nil: none.
func openArtifactFiles(ctx context.Context, cfg *config.Config, localDirs func(string) []string) (*artifacts.Store, error) {
	backend, err := storage.OpenArtifactBackend(ctx, cfg.Storage)
	if err != nil {
		return nil, fmt.Errorf("open the artifact storage: %w", err)
	}
	store, err := artifacts.New(artifacts.WithBasePath(cfg.Storage.ArtifactsPath), artifacts.WithBackend(backend), artifacts.WithLocalDirs(localDirs))
	if err != nil {
		return nil, fmt.Errorf("open the artifact storage: %w", err)
	}
	return store, nil
}

// attachmentDirs reads the projects' own attachment folders from the
// configuration. Without it a file in such a folder is refused, never lost.
func attachmentDirs(cfg *config.Config, configPath string) func(string) []string {
	reg := registry.New()
	reg.SetAgentModelCatalogue(cfg.AgentAdmin.ModelIDs())
	dir := resolveConfigsDir(configPath)
	if dir == "" {
		fmt.Fprintln(os.Stderr, "note: the configs folder was not found; attachments in a project's own email.attachment_store_dir will be refused")
		return nil
	}
	if _, err := reg.LoadUsable(dir); err != nil {
		fmt.Fprintf(os.Stderr, "note: the projects could not be read (%v); attachments in a project's own email.attachment_store_dir will be refused\n", err)
		return nil
	}
	return reg.EmailAttachmentDirs
}
