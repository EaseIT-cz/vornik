package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secrets"
)

// The mission page shows what a held draft would publish (GitHub #1295, missions
// design 10.18). No request may start a process, so the diff is read when the
// draft is held, and stored with the hold.

const (
	heldFiles      = 100
	heldFileText   = 40 << 10
	heldChangeText = 200 << 10
	heldFileRead   = 1 << 20 // a larger file is named, not read
)

// HeldChange is what a held draft changes, against its default branch, or for a
// round against the draft as it was. Its text
// was written by an agent.
type HeldChange struct {
	Title     string     `json:"title,omitempty"` // of the draft, as it would be sent
	Text      string     `json:"text,omitempty"`
	Files     []HeldFile `json:"files,omitempty"`
	MoreFiles int        `json:"moreFiles,omitempty"`
	Masked    int        `json:"masked,omitempty"`  // likely secrets that the texts do not show
	Problem   string     `json:"problem,omitempty"` // why texts are missing
}

// HeldFile is one changed file. A moved file is one removed and one added.
type HeldFile struct {
	Path    string `json:"path"`
	Added   int    `json:"added,omitempty"`
	Removed int    `json:"removed,omitempty"`
	Binary  bool   `json:"binary,omitempty"`
	Cut     bool   `json:"cut,omitempty"`  // Text is not the whole change
	Text    string `json:"text,omitempty"` // the diff from its first @@ line on
}

// HeldChangeOf returns the change a run was held with, nil when it stored none.
func HeldChangeOf(run *persistence.Execution) *HeldChange {
	var st struct {
		HeldPublish *struct {
			Change *HeldChange `json:"change"`
		} `json:"heldPublish"`
	}
	if run == nil || json.Unmarshal(run.StateSnapshot, &st) != nil || st.HeldPublish == nil {
		return nil
	}
	return st.HeldPublish.Change
}

// heldChangeOf reads the change of commit against base.
func heldChangeOf(ctx context.Context, dir, base, commit string, detector secrets.Detector) *HeldChange {
	c := &HeldChange{}
	span := base + "..." + commit
	out, err := gitExec.output(ctx, "-C", dir, "diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", span)
	if err != nil {
		c.Problem = "The change could not be read from the project's clone."
		return c
	}
	mask := func(s string, keepNames bool) string {
		found := detector.Scan([]byte(s))
		if keepNames { // a long file name is not a secret for its randomness alone
			found = dropHeuristicFindings(found)
		}
		c.Masked += len(found)
		return string(secrets.Redact([]byte(s), found))
	}
	if detector == nil {
		c.Problem = "The text of the change is not shown: this daemon has no secrets detector (secrets.enabled)."
	}
	total := 0
	for _, row := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		cols := strings.SplitN(row, "\t", 3)
		if len(cols) != 3 {
			continue
		}
		if len(c.Files) == heldFiles {
			c.MoreFiles++
			continue
		}
		path := cols[2]
		f := HeldFile{Path: spellOut(path), Binary: cols[0] == "-"}
		f.Added, _ = strconv.Atoi(cols[0]) // "-" for a binary file
		f.Removed, _ = strconv.Atoi(cols[1])
		if detector == nil {
			c.Files = append(c.Files, f)
			continue
		}
		f.Path = spellOut(mask(path, true))
		if !f.Binary {
			text, whole := heldFileDiff(ctx, dir, base, commit, span, path)
			text = spellOut(mask(text, false))
			f.Text = cutAtLine(text, min(heldFileText, heldChangeText-total))
			f.Cut = !whole || f.Text != text
			total += len(f.Text)
		}
		c.Files = append(c.Files, f)
	}
	return c
}

// say stores the draft's title and text, checked for secrets as the diff is.
func (c *HeldChange) say(title, text string, detector secrets.Detector) {
	if detector == nil {
		return // heldChangeOf has said why there is no text
	}
	mask := func(s string) string {
		found := detector.Scan([]byte(s))
		c.Masked += len(found)
		return spellOut(string(secrets.Redact([]byte(s), found)))
	}
	c.Title, c.Text = mask(title), mask(text)
}

// heldFileDiff is one file's diff; false when it is too large or unreadable.
func heldFileDiff(ctx context.Context, dir, base, commit, span, path string) (string, bool) {
	for _, rev := range []string{base, commit} {
		out, err := gitExec.output(ctx, "-C", dir, "cat-file", "-s", rev+":"+path)
		if err != nil {
			continue // added or removed: it is not on this side
		}
		if n, err := strconv.Atoi(strings.TrimSpace(string(out))); err != nil || n > heldFileRead {
			return "", false
		}
	}
	out, err := gitExec.output(ctx, "-C", dir, "diff", "--no-color", "--no-renames", "--no-ext-diff", "--no-textconv", span, "--", ":(top,literal)"+path)
	if err != nil {
		return "", false
	}
	if at := bytes.Index(out, []byte("\n@@")); at >= 0 {
		// Windows line ends are not worth a mark on every line.
		return strings.ToValidUTF8(strings.ReplaceAll(string(out[at+1:]), "\r\n", "\n"), "\uFFFD"), true
	}
	return "", true // a mode change, or an empty file
}

// cutAtLine keeps whole lines of at most n bytes.
func cutAtLine(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:strings.LastIndexByte(s[:max(n, 0)], '\n')+1]
}

// spellOut names the characters that hide or reorder text, so that a line reads
// as it runs.
func spellOut(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			fmt.Fprintf(&b, "<U+%04X>", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
