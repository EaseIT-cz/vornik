package agentbench

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// EvidenceCapBytes is 5 MB. A repeat over it keeps its hashes, copies
// nothing, and is marked incomplete (GitHub #1001, public agent benchmark
// design §8.2 item 1).
const EvidenceCapBytes = 5 << 20

// ProducedFiles is what a task repeat produced under its target: each
// regular file's hash and, under the cap, its bytes; anything that is not a
// regular file is listed by path and never followed.
type ProducedFiles struct {
	Hashes     map[string]string // path relative to the target -> "sha256:<hex>"
	Files      map[string][]byte // the same files' bytes; nil when Incomplete
	NonRegular []string          // symlinks and other non-regular entries
	Incomplete bool              // the files exceeded the cap and were not copied
}

// HashProduced reads every regular file under dir, recursively. A missing
// dir produced nothing (the grade then reports the missing package).
func HashProduced(dir string, capBytes int64) (ProducedFiles, error) {
	p := ProducedFiles{Hashes: map[string]string{}, Files: map[string][]byte{}}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	var total int64
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			p.NonRegular = append(p.NonRegular, rel)
			return nil
		}
		// Streamed: the hash never needs the whole file in memory, and the
		// bytes are kept only while the repeat is still under the cap
		// (review 80a1 F1).
		info, err := d.Info()
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		h := sha256.New()
		keep := !p.Incomplete && total+info.Size() <= capBytes
		var buf bytes.Buffer
		var w io.Writer = h
		if keep {
			w = io.MultiWriter(h, &buf)
		}
		n, err := io.Copy(w, f)
		if err != nil {
			return err
		}
		p.Hashes[rel] = "sha256:" + hex.EncodeToString(h.Sum(nil))
		total += n
		switch {
		case p.Incomplete:
		case keep && total <= capBytes:
			p.Files[rel] = buf.Bytes()
		default:
			p.Incomplete = true
		}
		return nil
	})
	if err != nil {
		return ProducedFiles{}, err
	}
	if p.Incomplete {
		p.Files = nil
	}
	sort.Strings(p.NonRegular)
	return p, nil
}
