package executor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rs/zerolog"
)

// stageAll is `git add -A` or `git add -u` for a tree an agent could write
// (GitHub #1698). Both start a git child in every gitlink's folder, which runs
// what that repository's config names, so every nested repository is left out
// by path: those the index already knows, and new ones, which would otherwise
// become gitlinks that point at a commit nobody else has. The files of a new
// one are not committed; before, they were not either.
//
// Both listings read the index and folder names and start nothing. The agent's
// container has ended by now, so nothing changes between a listing and the add.
func stageAll(ctx context.Context, dir, mode string, logger zerolog.Logger) ([]byte, error) {
	nested, err := nestedRepos(ctx, dir)
	if err != nil {
		return nil, err
	}
	if len(nested) == 0 {
		return gitExec.combined(ctx, "-C", dir, "add", mode)
	}
	logger.Warn().Str("dir", dir).Strs("nested", firstN(nested, 20)).Int("count", len(nested)).
		Msg("git repositories nested in the workspace are not committed")
	args := []string{"-C", dir, "add", mode, "--", "."}
	for _, p := range nested {
		args = append(args, ":(exclude,top,literal)"+p)
	}
	return gitExec.combined(ctx, args...)
}

// nestedRepos lists the gitlinks in dir's index, the tracked files that a
// repository now stands in place of (git lists those nowhere, and add would
// make them gitlinks), and the untracked folders that are repositories
// themselves (git prints those, and only those, with a slash at the end).
func nestedRepos(ctx context.Context, dir string) ([]string, error) {
	var out []string
	index, err := gitExec.output(ctx, "-C", dir, "ls-files", "-s", "-z")
	if err != nil {
		return nil, fmt.Errorf("git ls-files -s: %w", err)
	}
	for _, line := range strings.Split(string(index), "\x00") {
		meta, path, ok := strings.Cut(line, "\t")
		if ok && (strings.HasPrefix(meta, "160000 ") || standsARepo(filepath.Join(dir, path))) {
			out = append(out, path)
		}
	}
	untracked, err := gitExec.output(ctx, "-C", dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, fmt.Errorf("git ls-files --others: %w", err)
	}
	for _, path := range strings.Split(string(untracked), "\x00") {
		if strings.HasSuffix(path, "/") {
			out = append(out, strings.TrimSuffix(path, "/"))
		}
	}
	return out, nil
}

func standsARepo(path string) bool {
	if fi, err := os.Lstat(path); err != nil || !fi.IsDir() {
		return false
	}
	_, err := os.Lstat(filepath.Join(path, ".git"))
	return err == nil
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
