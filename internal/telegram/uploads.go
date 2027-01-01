package telegram

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"vornik.io/vornik/internal/safepath"
)

// uploadKept is how long a file sent without an active project is kept. Only
// its own turn reads it.
const uploadKept = 24 * time.Hour

// uploadFolder is the folder for the file of one message. Each message has its
// own, named after the chat and the message, so two files with one name do not
// replace each other: every photo is called photo.jpg (GitHub #1749).
//
// With an active project it is under <workspace>/<project>/uploads, one of the
// roots create_task takes input files from. Without one it is in a private
// folder below the temp folder of the machine.
func (b *Bot) uploadFolder(msg *Message) (string, error) {
	own := fmt.Sprintf("%d-%d", msg.ChatID, msg.ID)
	if p := b.getActiveProject(msg.ChatID); p != "" && b.projectWorkspacePath != "" {
		dir, err := safepath.JoinProject(b.projectWorkspacePath, p, "uploads", own)
		if err == nil {
			return dir, nil
		}
		b.logger.Warn().Err(err).Str("project_id", p).Msg("failed to build project upload path")
	}
	root := filepath.Join(os.TempDir(), fmt.Sprintf("vornik-telegram-uploads-%d", os.Getuid()))
	dir := filepath.Join(root, own)
	if err := safepath.EnsurePrivateDir(dir); err != nil {
		return "", err
	}
	removeOldUploads(root)
	return dir, nil
}

// removeOldUploads keeps the temp folder from growing with every photo.
func removeOldUploads(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > uploadKept {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}
