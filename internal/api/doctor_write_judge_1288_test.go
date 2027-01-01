package api

import (
	"strings"
	"testing"
)

func TestCheckWriteJudge1288(t *testing.T) {
	for says, st := range map[string]WriteJudgeState{
		"nothing to check": {}, "1 projects have": {Projects: 1}, "project p": {Projects: 1, Problems: []string{"project p: same family"}},
	} {
		want := "OK"
		if len(st.Problems) > 0 {
			want = "WARNING"
		}
		h := &DoctorHandlers{}
		if got := h.checkWriteJudge(); got.Status != "SKIPPED" {
			t.Errorf("not wired: %+v", got)
		}
		h.SetWriteJudge(func() WriteJudgeState { return st })
		got := h.checkWriteJudge()
		if got.Status != want || got.Name != "write_judge" || !strings.Contains(got.Message, says) {
			t.Errorf("want %s: %+v", want, got)
		}
	}
}
