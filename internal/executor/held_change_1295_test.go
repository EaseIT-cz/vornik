package executor

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/secrets"
)

// tokenDetector1295 finds one made-up kind of token.
type tokenDetector1295 struct{}

func (tokenDetector1295) Scan(text []byte) (out []secrets.Finding) {
	for _, at := range regexp.MustCompile(`tok_[a-z]+`).FindAllIndex(text, -1) {
		out = append(out, secrets.Finding{Type: "token", Start: at[0], End: at[1]})
	}
	return out
}

// heldRepo1295 has origin/main at one commit and returns the commit of change.
func heldRepo1295(t *testing.T, change func(dir string)) (dir, commit string) {
	t.Helper()
	dir = t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "old.txt"), []byte("one\ntwo\n"), 0o644))
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "base")
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	change(dir)
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "work")
	return dir, strings.TrimSpace(gitIn(t, dir, "rev-parse", "HEAD"))
}

func put1295(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
}

// The page shows the operator what a held draft would publish (GitHub #1295).
func TestHeldChange1295_EveryFileOfTheHeldCommit(t *testing.T) {
	dir, sha := heldRepo1295(t, func(dir string) {
		put1295(t, dir, "old.txt", "one\nTWO tok_abc <b>\n")
		put1295(t, dir, "a dir/\"odd\" é.txt", "new\n")
		put1295(t, dir, ":(glob)x.txt", "magic\n")
		put1295(t, dir, "pic.bin", "\x00\x01\x02")
		put1295(t, dir, "bidi.txt", "a\u202eb\n")
	})
	c := heldChangeOf(context.Background(), dir, "origin/main", sha, tokenDetector1295{})
	require.Empty(t, c.Problem)
	require.Len(t, c.Files, 5)
	byPath := map[string]HeldFile{}
	for _, f := range c.Files {
		byPath[f.Path] = f
	}
	old := byPath["old.txt"]
	assert.Equal(t, 1, old.Added)
	assert.Equal(t, 1, old.Removed)
	assert.True(t, strings.HasPrefix(old.Text, "@@"), "git's header lines are left out: %q", old.Text)
	assert.Contains(t, old.Text, "-two\n+TWO ")
	assert.Contains(t, old.Text, "<b>", "text is stored as it is; the page escapes it")
	assert.NotContains(t, old.Text, "tok_abc")
	assert.Equal(t, 1, c.Masked)
	assert.Contains(t, byPath["a dir/\"odd\" é.txt"].Text, "+new")
	assert.Contains(t, byPath[":(glob)x.txt"].Text, "+magic", "a path is not a pattern")
	assert.True(t, byPath["pic.bin"].Binary)
	assert.Contains(t, byPath["bidi.txt"].Text, "a<U+202E>b", "a character that reorders a line is spelled out")
}

func TestHeldChange1295_Limits(t *testing.T) {
	dir, sha := heldRepo1295(t, func(dir string) {
		put1295(t, dir, "a-long.txt", strings.Repeat("0123456789 tok_abc\n", 5000))
		for i := range 7 {
			put1295(t, dir, "b"+string(rune('0'+i))+".txt", strings.Repeat("0123456789\n", 3500))
		}
		put1295(t, dir, "c-huge.txt", strings.Repeat("x", heldFileRead+1))
	})
	c := heldChangeOf(context.Background(), dir, "origin/main", sha, tokenDetector1295{})
	total := 0
	for _, f := range c.Files {
		assert.LessOrEqual(t, len(f.Text), heldFileText, f.Path)
		total += len(f.Text)
	}
	assert.LessOrEqual(t, total, heldChangeText)
	assert.True(t, c.Files[0].Cut)
	assert.True(t, strings.HasSuffix(c.Files[0].Text, "\n"), "cut at the end of a line")
	assert.NotContains(t, c.Files[0].Text, "tok_abc")
	last := c.Files[len(c.Files)-1]
	assert.Equal(t, "c-huge.txt", last.Path)
	assert.True(t, last.Cut)
	assert.Empty(t, last.Text)

	dir, sha = heldRepo1295(t, func(dir string) {
		for i := range heldFiles + 3 {
			put1295(t, dir, "f"+strings.Repeat("x", i)+".txt", "1\n")
		}
	})
	c = heldChangeOf(context.Background(), dir, "origin/main", sha, tokenDetector1295{})
	assert.Len(t, c.Files, heldFiles)
	assert.Equal(t, 3, c.MoreFiles)
}

// Without a detector nothing says that a line holds no secret.
func TestHeldChange1295_NoDetectorNoText(t *testing.T) {
	dir, sha := heldRepo1295(t, func(dir string) { put1295(t, dir, "new.txt", "tok_abc\n") })
	c := heldChangeOf(context.Background(), dir, "origin/main", sha, nil)
	require.Len(t, c.Files, 1)
	assert.Equal(t, "new.txt", c.Files[0].Path)
	assert.Equal(t, 1, c.Files[0].Added)
	assert.Empty(t, c.Files[0].Text)
	assert.NotEmpty(t, c.Problem)

	c = heldChangeOf(context.Background(), dir, "origin/gone", sha, tokenDetector1295{})
	assert.NotEmpty(t, c.Problem)
	assert.Empty(t, c.Files)
}

func TestHeldChange1295_WhatTheDraftSaysIsMasked(t *testing.T) {
	c := &HeldChange{}
	c.say("fix: tok_abc", "a\u202eb tok_abc", tokenDetector1295{})
	assert.NotContains(t, c.Title+c.Text, "tok_abc")
	assert.Contains(t, c.Text, "a<U+202E>b")
	assert.Equal(t, 2, c.Masked)

	c = &HeldChange{}
	c.say("fix: tok_abc", "tok_abc", nil)
	assert.Empty(t, c.Title+c.Text, "nothing is stored unchecked")
}
