package api

import (
	"strings"
	"testing"
)

// #1316: files that disclosure marks keep out of a project were invisible after
// the first pass; the doctor names them and the setting.
func TestMirrorLine_SaysWhatTheMarksKeepOut_1316(t *testing.T) {
	line, warn := mirrorLine(ProvenanceCloneStatus{ProjectID: "p", MirrorCounts: map[string]int{"unchanged": 9, "kept_out": 3}})
	if warn || !strings.Contains(line, "keep 3 file(s) out") || !strings.Contains(line, "memory.mirror_marked_files") {
		t.Errorf("warn %v, line %q", warn, line)
	}
	if line, _ := mirrorLine(ProvenanceCloneStatus{ProjectID: "p", MirrorCounts: map[string]int{"unchanged": 9}}); strings.Contains(line, "marks") {
		t.Errorf("nothing kept out, line %q", line)
	}
}
