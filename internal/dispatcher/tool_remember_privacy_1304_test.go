package dispatcher

import (
	"strings"
	"testing"
)

// GitHub #1304: a personal note is stored in the project's memory, where other
// members can recall it. Until 2026-12-24 the tool promised "only the speaker
// can read it". The project is the boundary; the texts must say so.
func TestRemember_NeverPromisesThatAPersonalNoteIsPrivate(t *testing.T) {
	texts := map[string]string{
		"not built":      rememberSaveNotBuilt(memoryScopePersonal).Content,
		"names a person": sharedNEDBlockRefusal([]string{"Carol"}),
		"check failed":   sharedNEDErrorRefusal(),
	}
	for _, tool := range DispatcherTools() {
		if tool.Function.Name == "remember" {
			texts["tool"] = tool.Function.Description + string(tool.Function.Parameters)
		}
	}
	if texts["tool"] == "" {
		t.Fatal("the remember tool was not examined")
	}
	for where, text := range texts {
		for _, promise := range []string{"only the speaker", "only you", "personal profile"} {
			if strings.Contains(strings.ToLower(text), promise) {
				t.Errorf("%s: says %q, which nothing enforces:\n%s", where, promise, text)
			}
		}
	}
	for where, text := range texts {
		if !strings.Contains(text, "others in the project can recall it") && where != "check failed" {
			t.Errorf("%s: does not say who can recall a personal note:\n%s", where, text)
		}
	}
}
