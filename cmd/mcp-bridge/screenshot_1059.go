package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// web_screenshot in the bridge (design https://docs.vornik.io
// 2026-12-10-scraper-web-screenshot-design.md §3 and §4, GitHub #1059).
//
// The bridge is the one naming authority for screenshot files: it is the only
// part that sees artifacts/out/. It also packs a `path` call's page and its
// files into a bundle, read through one os.Root so a symlink planted in the
// workspace cannot pull a file from outside it.

const (
	// bridgeReadLimit is the most the bridge reads of a daemon answer; one
	// byte more is refused before any parse (design §4).
	bridgeReadLimit = 32 * 1024 * 1024
	bundleMaxFiles  = 50
	bundleMaxBytes  = 4 * 1024 * 1024
	// daemonOldBodyLimit is an old daemon's MCP body limit, for the hint on
	// a refused bundle.
	daemonOldBodyLimit = 1 << 20
)

var screenshotStemRE = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// screenshotFile is one image the daemon checked; the bridge names it.
type screenshotFile struct {
	Index  int    `json:"index"`
	Stem   string `json:"stem"`
	Format string `json:"format"`
	Data   string `json:"data"`
}

func isScreenshotTool(name string) bool {
	return name == "web_screenshot" || strings.HasSuffix(name, "__web_screenshot")
}

// bundleFile is one file of a `path` call's page.
type bundleFile struct {
	Path string `json:"path"`
	Data string `json:"data"`
}

// prepareScreenshotArgs turns a `path` argument into the page's bundle: the
// files in the page's directory and below, at most 50 and 4 MiB, symlinks
// skipped. A call without `path` is returned unchanged.
func prepareScreenshotArgs(argsJSON, workspace string) (string, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &m); err != nil || m == nil {
		return argsJSON, nil
	}
	p, ok := m["path"].(string)
	if !ok {
		return argsJSON, nil
	}
	entry := path.Clean(p)
	if p == "" || path.IsAbs(p) || entry == ".." || strings.HasPrefix(entry, "../") {
		return "", fmt.Errorf("web_screenshot: path %q must be a file inside your workspace", p)
	}
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return "", fmt.Errorf("web_screenshot: open the workspace: %w", err)
	}
	defer func() { _ = root.Close() }()
	if info, err := root.Lstat(entry); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("web_screenshot: path %q is not a file in your workspace", p)
	}
	dir := path.Dir(entry)
	files, err := readBundle(root, dir)
	if err != nil {
		return "", err
	}
	rel := strings.TrimPrefix(entry, dir+"/")
	if dir == "." {
		rel = entry
	}
	delete(m, "path")
	m["entry"] = rel
	m["bundle"] = files
	out, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func readBundle(root *os.Root, dir string) ([]bundleFile, error) {
	var files []bundleFile
	total := 0
	err := fs.WalkDir(root.FS(), dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// WalkDir descends directories itself; symlinks (also to
		// directories) and devices are neither read nor followed.
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if len(files) == bundleMaxFiles {
			return fmt.Errorf("web_screenshot: the page's directory has more than %d files", bundleMaxFiles)
		}
		f, err := root.Open(p)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(f, int64(bundleMaxBytes-total)+1))
		_ = f.Close()
		if err != nil {
			return err
		}
		total += len(data)
		if total > bundleMaxBytes {
			return fmt.Errorf("web_screenshot: the page's files are over %d bytes", bundleMaxBytes)
		}
		rel := strings.TrimPrefix(p, dir+"/")
		if dir == "." {
			rel = p
		}
		files = append(files, bundleFile{Path: rel, Data: base64.StdEncoding.EncodeToString(data)})
		return nil
	})
	return files, err
}

// writeScreenshotFiles writes each file as artifacts/out/<stem>-<n>.<format>
// with n above every number already used (createNext), never overwriting,
// and returns one line per index for the agent.
func writeScreenshotFiles(workspace string, files []screenshotFile) ([]string, error) {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return nil, fmt.Errorf("open the workspace: %w", err)
	}
	defer func() { _ = root.Close() }()
	if err := root.Mkdir("artifacts", 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	if err := root.Mkdir("artifacts/out", 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	var lines []string
	for _, f := range files {
		if !screenshotStemRE.MatchString(f.Stem) || (f.Format != "png" && f.Format != "jpg") {
			return lines, fmt.Errorf("refused a screenshot named %q.%q", f.Stem, f.Format)
		}
		data, err := base64.StdEncoding.DecodeString(f.Data)
		if err != nil {
			return lines, fmt.Errorf("screenshot %d is not base64", f.Index)
		}
		name, err := createNext(root, f.Stem, f.Format, data)
		if err != nil {
			return lines, err
		}
		lines = append(lines, fmt.Sprintf("image %d: %s", f.Index, name))
	}
	return lines, nil
}

// createNext writes data as artifacts/out/<stem>-<n>.<format>, n one more
// than the highest number that stem and format already use (GitHub #1108
// item 12: one directory listing, not one probe per number), never
// overwriting: a name taken in between moves on to the next number.
func createNext(root *os.Root, stem, format string, data []byte) (string, error) {
	n, err := highestScreenshotNumber(root, stem, format)
	if err != nil {
		return "", err
	}
	for tries := 0; tries < 100; tries++ {
		n++
		name := fmt.Sprintf("artifacts/out/%s-%d.%s", stem, n, format)
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, werr := f.Write(data)
		cerr := f.Close()
		if werr != nil {
			return "", werr
		}
		return name, cerr
	}
	return "", fmt.Errorf("no free name for %s", stem)
}

// highestScreenshotNumber returns the highest n of an existing
// artifacts/out/<stem>-<n>.<format>, or 0.
func highestScreenshotNumber(root *os.Root, stem, format string) (int, error) {
	entries, err := fs.ReadDir(root.FS(), "artifacts/out")
	if err != nil {
		return 0, err
	}
	prefix, suffix := stem+"-", "."+format
	highest := 0
	for _, e := range entries {
		num, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok {
			continue
		}
		if num, ok = strings.CutSuffix(num, suffix); !ok || num == "" || len(num) > 9 {
			continue
		}
		v, err := strconv.Atoi(num)
		if err != nil || v < 1 || strconv.Itoa(v) != num {
			continue
		}
		highest = max(highest, v)
	}
	return highest, nil
}

// readDaemonAnswer reads at most bridgeReadLimit bytes and refuses one more.
func readDaemonAnswer(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, bridgeReadLimit+1))
	if err != nil {
		return nil, fmt.Errorf("read the daemon's answer: %w", err)
	}
	if len(body) > bridgeReadLimit {
		return nil, fmt.Errorf("the daemon's answer is over %d bytes; nothing was written", bridgeReadLimit)
	}
	return body, nil
}

// screenshotText adds the file lines, or names the gap when an old daemon
// sent a capture summary but no files key at all.
func screenshotText(text string, files *[]screenshotFile, workspace string) (string, error) {
	if files == nil {
		var sum struct {
			Images []json.RawMessage `json:"images"`
		}
		if json.Unmarshal([]byte(text), &sum) == nil && len(sum.Images) > 0 {
			return text + "\n\nNote: this Vornik is too old to deliver screenshots; no image was saved.", nil
		}
		return text, nil
	}
	lines, err := writeScreenshotFiles(workspace, *files)
	if err != nil {
		// Files written before the failure stay and are harvested, so say
		// which (review 201e).
		if len(lines) > 0 {
			return "", fmt.Errorf("%w; already saved:\n%s", err, strings.Join(lines, "\n"))
		}
		return "", err
	}
	if len(lines) == 0 {
		return text, nil
	}
	return text + "\n\nSaved for your next step:\n" + strings.Join(lines, "\n"), nil
}
