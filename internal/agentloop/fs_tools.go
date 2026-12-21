package agentloop

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

func init() {
	Handlers["file_read"] = fileRead
	Handlers["file_write"] = fileWrite
	Handlers["file_edit"] = fileEdit
	Handlers["read_many_files"] = readManyFiles
}

const (
	fileReadCap      = 30000  // bytes — bash `head -c`
	readManyFileCap  = 30000  // characters — python str slicing
	readManyTotalCap = 120000 // characters
)

// afterResolve is a test seam that runs between resolvePath and the open in
// the read tools, so a symlink swap in that window is deterministic (GitHub
// #455). Nil outside tests.
var afterResolve func(resolved string)

func fileRead(env Env, raw json.RawMessage) string {
	a := decodeArgs(raw)
	path := a.str("path", "")
	if path == "" || path == "null" {
		return "ERROR: path is required"
	}
	resolved, err := resolvePath(env.Workspace, path)
	if err != nil {
		return err.Error()
	}
	if strings.HasPrefix(resolved, toolResultsDir(env.Workspace)) {
		return toolResultsRefusal(resolved)
	}
	if afterResolve != nil {
		afterResolve(resolved)
	}
	data, size, err := readInWorkspace(env.Workspace, resolved, fileReadCap)
	if err != nil {
		return "ERROR: file not found: " + resolved
	}
	if len(data) > fileReadCap {
		// Cap file output to 30KB to avoid blowing up the LLM context
		// window. Large files cause degenerate tool loops.
		return string(data[:fileReadCap]) + fmt.Sprintf("\n\n[... truncated at 30KB, total %d bytes]", size)
	}
	return string(data)
}

func fileWrite(env Env, raw json.RawMessage) string {
	a := decodeArgs(raw)
	path := a.str("path", "")
	content := a.str("content", "")
	if path == "" || path == "null" {
		return "ERROR: path is required"
	}
	if content == "" || content == "null" {
		return "ERROR: content is required for file_write. If the content was cut off, your context window may be exhausted — try writing a shorter version of the file, or break it into multiple smaller file_write calls."
	}
	// GitHub #612: before the path is resolved, so a merged turn is reported
	// first whatever the path; nothing is written either way.
	if refusal := mergedToolCallRefusal(content); refusal != "" {
		return refusal
	}
	resolved, err := resolvePath(env.Workspace, path)
	if err != nil {
		return err.Error()
	}
	root, rel, err := workspaceRoot(env.Workspace, resolved)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		return "ERROR: " + err.Error()
	}
	// An existing file with no write bit is refused by its mode, as
	// file_edit refuses it, so a staged broker document (0444, broker design
	// §18.7 F6) stays unchanged even for a privileged user (review
	// 20261003-6fec item 1).
	st, statErr := root.Lstat(rel)
	if statErr == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o222 == 0 {
		return "ERROR: the file is read-only: " + resolved
	}
	// GitHub #843: the bytes the file already holds used to be rewritten and
	// answered "OK: wrote", so a weak model wrote them again until the loop
	// detector killed the run (18 of 196 calibration runs). Read only when
	// the sizes match; a symlink or directory falls through to the write.
	if statErr == nil && st.Mode().IsRegular() && st.Size() == int64(len(content)) {
		if cur, err := root.ReadFile(rel); err == nil && string(cur) == content {
			return fmt.Sprintf("OK: %s already holds exactly this content (%d bytes); nothing was written. "+
				"Do not write it again: go on with your next step.", resolved, len(content))
		}
	}
	if err := root.WriteFile(rel, []byte(content), 0o644); err != nil {
		return "ERROR: " + err.Error()
	}
	return fmt.Sprintf("OK: wrote %d bytes to %s", len(content), resolved)
}

// fileEdit is the exact-string replace. D1 (design §3.1): the python
// implementation decoded with errors="replace" and re-encoded, so an invalid
// UTF-8 byte in an edited file became U+FFFD; this works on bytes and leaves
// it. The reported length is a character count, as python's len() was.
func fileEdit(env Env, raw json.RawMessage) string {
	a := decodeArgs(raw)
	path := a.str("path", "")
	oldStr := a.str("old_string", "")
	newStr := a.str("new_string", "")
	replaceAll := a.boolFlag("replace_all")
	if path == "" || path == "null" {
		return "ERROR: path is required"
	}
	if oldStr == "" {
		return "ERROR: old_string is required (empty match would match everywhere)"
	}
	// GitHub #612: before the path is resolved, as in fileWrite.
	if refusal := mergedToolCallRefusal(newStr); refusal != "" {
		return refusal
	}
	resolved, err := resolvePath(env.Workspace, path)
	if err != nil {
		return err.Error()
	}
	root, rel, err := workspaceRoot(env.Workspace, resolved)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	defer func() { _ = root.Close() }()
	st, err := root.Stat(rel)
	if err != nil || !st.Mode().IsRegular() {
		return "ERROR: file not found: " + resolved
	}
	// The edit replaces the file by rename, which a read-only mode does not
	// stop: refuse it here, as file_write's open is refused (a staged broker
	// document is 0444, broker design §18.7 F6).
	if st.Mode().Perm()&0o222 == 0 {
		return "ERROR: the file is read-only: " + resolved
	}
	data, err := root.ReadFile(rel)
	if err != nil {
		return "ERROR: file not found: " + resolved
	}
	content := string(data)
	count := strings.Count(content, oldStr)
	if count == 0 {
		return editNotFound(resolved, content, oldStr)
	}
	if count > 1 && !replaceAll {
		return fmt.Sprintf("ERROR: old_string matches %d times — pass replace_all=true to replace every occurrence, or provide a longer old_string that uniquely identifies the location", count)
	}
	// GitHub #831: a no-op used to be written and answered "OK: replaced",
	// which invited the same call again (8 of 15 file_edit loop kills). It is
	// checked after the multi-match answer, which says more for that input.
	if oldStr == newStr {
		return "ERROR: new_string is the same as old_string, so this edit changes nothing and " + resolved +
			" was not written. Put the text you want in new_string; if the file is already right, stop editing it and go on with your next step."
	}
	var updated string
	replaced := 1
	if replaceAll {
		updated = strings.ReplaceAll(content, oldStr, newStr)
		replaced = count
	} else {
		updated = strings.Replace(content, oldStr, newStr, 1)
	}
	tmp := filepath.Join(filepath.Dir(rel), ".vornik-edit-"+rand.Text())
	if err := replaceInRoot(root, rel, tmp, []byte(updated), st.Mode().Perm()); err != nil {
		return "ERROR: " + err.Error()
	}
	return fmt.Sprintf("OK: replaced %d occurrence(s) in %s (%d bytes)", replaced, resolved, utf8.RuneCountInString(updated))
}

// editNotFound answers a file_edit whose old_string is not in the file: where,
// how the text differs, and what to do next (GitHub #831; a bare "not found"
// gave a weak model nothing to correct, 5 of 15 file_edit loop kills).
func editNotFound(path, content, oldStr string) string {
	lines := strings.Count(content, "\n")
	if content != "" && !strings.HasSuffix(content, "\n") {
		lines++
	}
	return fmt.Sprintf("ERROR: old_string not found in %s (%d lines). %s The file may have changed since you read it: "+
		"file_read it again and copy old_string exactly from that, or rewrite the file with file_write.",
		path, lines, editMissHint(content, oldStr))
}

func editMissHint(content, oldStr string) string {
	if squeezed := strings.Join(strings.Fields(oldStr), " "); squeezed != "" &&
		strings.Contains(strings.Join(strings.Fields(content), " "), squeezed) {
		return "It matches if whitespace is ignored: the whitespace inside or around it differs from the file's."
	}
	first := ""
	for _, l := range strings.Split(oldStr, "\n") {
		if first = strings.TrimSpace(l); first != "" {
			break
		}
	}
	if first == "" {
		return "old_string holds only whitespace; include a line of the file's text."
	}
	for i, l := range strings.Split(content, "\n") {
		if strings.TrimSpace(l) == first {
			return fmt.Sprintf("Its first non-blank line matches line %d of the file, but the rest does not match exactly.", i+1)
		}
	}
	if r := []rune(first); len(r) > 80 {
		first = string(r[:80]) + "…"
	}
	return fmt.Sprintf("No line of the file matches its first non-blank line, %q.", first)
}

func readManyFiles(env Env, raw json.RawMessage) string {
	a := decodeArgs(raw)
	paths := a.strList("paths")
	if len(paths) == 0 {
		return "ERROR: paths array is required"
	}
	ws := realpath(env.Workspace)
	var parts []string
	total := 0
	for _, p := range paths {
		if total >= readManyTotalCap {
			parts = append(parts, fmt.Sprintf("===== SKIPPED (total cap reached): %s =====", p))
			continue
		}
		resolved, err := resolvePath(ws, p)
		if err != nil {
			parts = append(parts, fmt.Sprintf("===== ERROR: path escapes workspace: %s =====", p))
			continue
		}
		if afterResolve != nil {
			afterResolve(resolved)
		}
		// The cap is CHARACTERS (python sliced the decoded text), so the
		// bounded read has to admit up to UTFMax bytes per character plus one
		// sentinel character: 120,001 bytes, still O(cap) and independent of
		// the file's length. Reading cap+1 BYTES here (01cbba7a, kept by the
		// bounded-read fix) truncated a 40,000-byte file of 20,000 two-byte
		// runes that python returned whole and split the last rune, handing
		// the model invalid UTF-8 (found 2026-09-05 validating the audit).
		data, size, err := readInWorkspace(ws, resolved, readManyFileCap*utf8.UTFMax)
		if errors.Is(err, errNotRegular) || errors.Is(err, fs.ErrNotExist) {
			parts = append(parts, fmt.Sprintf("===== FILE: %s =====", p), "ERROR: file not found")
			continue
		}
		if err != nil {
			parts = append(parts, fmt.Sprintf("===== FILE: %s =====", p), "ERROR: "+err.Error())
			continue
		}
		text := string(data)
		truncated := utf8.RuneCountInString(text) > readManyFileCap
		if truncated {
			text = runeSlice(text, readManyFileCap)
		}
		parts = append(parts, fmt.Sprintf("===== FILE: %s =====", p), text)
		if truncated {
			parts = append(parts, fmt.Sprintf("[... truncated at 30KB, total %d bytes]", size))
		}
		total += utf8.RuneCountInString(text)
	}
	body := strings.Join(parts, "\n")
	if utf8.RuneCountInString(body) > readManyTotalCap {
		body = runeSlice(body, readManyTotalCap) + "\n[... output truncated at 120KB]"
	}
	return body
}

// workspaceRoot keeps compatibility path resolution separate from the actual
// I/O boundary. Root rejects symlinks escaping the workspace, including links
// with missing targets and links swapped after resolvePath (audit 2026-09-05).
func workspaceRoot(workspace, resolved string) (*os.Root, string, error) {
	ws := realpath(workspace)
	rel, err := filepath.Rel(ws, resolved)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(ws)
	return root, rel, err
}

// replaceInRoot creates exclusively before registering cleanup: a preexisting
// file (including a symlink) must never be overwritten or removed on collision.
func replaceInRoot(root *os.Root, name, tmp string, data []byte, mode os.FileMode) error {
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

// errNotRegular: the opened name is not a regular file (a directory, a
// device), which the read tools report as "file not found".
var errNotRegular = errors.New("not a regular file")

// readInWorkspace opens resolved through the workspace Root, so a name swapped
// for an escaping symlink after resolvePath is refused rather than followed
// (GitHub #455; the writes have done this since the 2026-09-05 audit). The
// regular-file check is made on the opened descriptor, so the bytes read are
// those of the file checked. A symlink that stays inside is followed.
func readInWorkspace(workspace, resolved string, limitBytes int) ([]byte, int64, error) {
	root, rel, err := workspaceRoot(workspace, resolved)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(rel)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()
	return readFilePrefix(f, limitBytes)
}

// readFilePrefix bounds input allocation independently of the file's length.
// The extra byte detects truncation even if stat size is stale or unavailable
// for a virtual file; size is informational and never smaller than bytes read.
func readFilePrefix(f *os.File, limitBytes int) ([]byte, int64, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !st.Mode().IsRegular() {
		return nil, 0, errNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limitBytes)+1))
	if err != nil {
		return nil, 0, err
	}
	return data, max(st.Size(), int64(len(data))), nil
}

// toolResultsRefusal refuses a direct read of a spilled tool result and names
// the call that reads it (GitHub #1221, agent runtime contract design §8.2b).
func toolResultsRefusal(resolved string) string {
	msg := "ERROR: .tool_results is only readable through tool_result_read"
	if id, ok := strings.CutSuffix(filepath.Base(resolved), ".txt"); ok && id != "" && id != ".tool_results" {
		msg += `: call tool_result_read with {"tool_call_id":"` + id + `"}`
	}
	return msg
}
