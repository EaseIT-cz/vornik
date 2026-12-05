package agentbench

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// recordProduced journals a graded repeat's produced-file hashes and, with an
// evidence directory, writes its files. A repeat over the cap is marked
// incomplete and writes nothing (see EvidenceCapBytes). A failed write marks
// that repeat incomplete with the reason and never stops the arm: one full
// disk must not lose a run's other repeats (review 80a1 F3).
func (r *Runner) recordProduced(run *TaskRun, p *ProducedFiles) {
	if p == nil {
		return
	}
	run.ProducedSHA256 = p.Hashes
	run.ProducedNonRegular = p.NonRegular
	run.EvidenceIncomplete = p.Incomplete
	if r.EvidenceDir == "" || p.Incomplete {
		return
	}
	if err := writeEvidence(r.EvidenceDir, fmt.Sprintf("%s-r%d", run.TaskID, run.Repeat), p.Files); err != nil {
		run.EvidenceIncomplete = true
		run.EvidenceError = err.Error()
	}
}

// escapes reports whether a relative path would leave its root.
func escapes(rel string) bool {
	clean := filepath.Clean(filepath.FromSlash(rel))
	return rel == "" || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator))
}

// writeEvidence writes files under dir/name. name and every path are checked
// not to leave it; the repeat's directory is recreated empty, so nothing an
// earlier run left there (a symlink included) is followed; and each file is
// created exclusively without following a symlink (review 80a1 F2).
func writeEvidence(dir, name string, files map[string][]byte) error {
	if escapes(name) || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("evidence name %q is not a single path element", name)
	}
	root := filepath.Join(dir, name)
	if err := os.RemoveAll(root); err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	for rel, b := range files {
		if escapes(rel) {
			return fmt.Errorf("produced path %q leaves the evidence directory", rel)
		}
		p := filepath.Join(root, filepath.Clean(filepath.FromSlash(rel)))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|noFollow, 0o644)
		if err != nil {
			return err
		}
		if _, err := f.Write(b); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}
