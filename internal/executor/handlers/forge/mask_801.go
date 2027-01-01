package forge

// GitHub #801 B (github-app-channel design, "A review good by default"):
// mask every secret the daemon's detector finds in a diff before any model
// reads it, and prove the mask by scanning the result again.

import (
	"bytes"
	"errors"
	"regexp"

	"vornik.io/vornik/internal/secrets"
)

// errNoDetector refuses masking with no detector: a mask that cannot be
// proven is not done.
var errNoDetector = errors.New("forge.fetch_diff: mask_secrets needs the secret detector (secrets.enabled); enable it, or use the github-review workflow")

// indexLineRE is the one exempt line: an index line of blob hashes and an
// optional mode, nothing else, so no value can hide in it.
var indexLineRE = regexp.MustCompile(`^index [0-9a-f]{7,64}\.\.[0-9a-f]{7,64}( [0-7]{6})?$`)

// onIndexLine reports whether at falls on such a line.
func onIndexLine(text []byte, at int) bool {
	start := bytes.LastIndexByte(text[:at], '\n') + 1
	end := bytes.IndexByte(text[start:], '\n')
	line := text[start:]
	if end >= 0 {
		line = text[start : start+end]
	}
	return indexLineRE.Match(line)
}

// keepDiffFinding reports whether f counts for the diff: every finding but an
// entropy one on an exact index line. The mask and its proof use the same rule.
func keepDiffFinding(text []byte, f secrets.Finding) bool {
	return f.Type != secrets.FindingTypeEntropy || !onIndexLine(text, f.Start)
}

// diffFindings is d's findings in text that count for the diff, in the
// detector's order: its one caller (diff_part_serve_814.go) only asks whether
// there are any; masking sorts its own (secrets.MaskProven).
func diffFindings(d secrets.Detector, text []byte) []secrets.Finding {
	var out []secrets.Finding
	for _, f := range d.Scan(text) {
		if keepDiffFinding(text, f) {
			out = append(out, f)
		}
	}
	return out
}

// lineByLine splits a finding that covers several lines, such as a private
// key, into one for each line, after the line's diff mark. The masked diff
// then keeps its lines, and a review comment still lands on the right one
// (GitHub #1426).
type lineByLine struct{ secrets.Detector }

func (l lineByLine) Scan(text []byte) []secrets.Finding {
	var out []secrets.Finding
	for _, f := range l.Detector.Scan(text) {
		if f.Start < 0 || f.End > len(text) {
			out = append(out, f) // not ours to mend: Redact skips it, the proof counts it
			continue
		}
		for f.Start < f.End {
			part := f
			nl := bytes.IndexByte(text[f.Start:f.End], '\n')
			if nl >= 0 {
				part.End = f.Start + nl
			}
			part.Match = string(text[part.Start:part.End])
			if part.End > part.Start {
				out = append(out, part)
			}
			if nl < 0 {
				break
			}
			f.Start = part.End + 1
			if f.Start < f.End && text[f.Start] != '\n' { // an empty line may carry no mark
				f.Start++
			}
		}
	}
	return out
}

// maskDiff returns the masked diff and the count per finding type, or an
// error when there is no detector or the rescan still finds something. It is
// secrets.MaskProven with the index-line exemption (CI outcomes design §19.2),
// line by line.
func maskDiff(d secrets.Detector, diff []byte) ([]byte, map[string]int, error) {
	if d == nil {
		return nil, nil, errNoDetector
	}
	masked, counts, err := secrets.MaskProven(lineByLine{d}, diff, keepDiffFinding)
	if errors.Is(err, secrets.ErrMaskNotProven) {
		return nil, nil, errors.New("forge.fetch_diff: the mask did not hold: the rescan still finds secret-shaped values; the diff was not handed on")
	}
	return masked, counts, err
}
