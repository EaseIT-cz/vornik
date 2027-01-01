package memoryscope

import "testing"

// 2026-12-24: "https://user:token@host/owner/repo" became
// "user/token@host/owner/repo", so the token stood in the scope's name.
func TestNormalizeRemote_LeavesNoCredential(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:tok@git.example/o/r.git": "git.example/o/r",
		"https://tok@git.example/o/r":          "git.example/o/r",
		"https://u:p@ss@git.example/o/r":       "git.example/o/r",
		"ssh://git@git.example/o/r.git":        "git.example/o/r",
		"git@git.example:o/r.git":              "git.example/o/r",
		"https://git.example/o/r@v2":           "git.example/o/r@v2",
		"https://git.example":                  "git.example",
	} {
		if got := NormalizeRemote(in); got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}
