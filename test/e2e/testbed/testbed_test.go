//go:build e2e_http

package testbed

import (
	"os"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/testenv"
)

func TestMain(m *testing.M) {
	os.Exit(testenv.Main(m, func(m *testing.M) int {
		code := Main(m)
		for _, w := range worlds {
			w.Close(code != 0)
		}
		return code
	}))
}

// one daemon of each edition serves every test here that does not stop it.
var worlds = map[bool]*World{}

func inEachEdition(t *testing.T, test func(*testing.T, *World)) {
	for name, ee := range map[string]bool{"community": false, "enterprise": true} {
		if ee && !HasEnterprise() {
			continue // the Community tree has no such program
		}
		t.Run(name, func(t *testing.T) {
			if worlds[ee] == nil {
				w, err := New(Options{Enterprise: ee})
				if err != nil {
					t.Fatal(err)
				}
				worlds[ee] = w
			}
			test(t, worlds[ee])
		})
	}
}

// The example data and both sign-ins hold in each edition: other tests build
// on them, so what they promise is checked here once.
func TestTheExampleData(t *testing.T) {
	inEachEdition(t, func(t *testing.T, w *World) {
		x := w.Seed(t)
		w.SignIn(t, Administrator)
		w.SignIn(t, Viewer, Shop)
		if x.Artifact == "" || x.Proposal == "" || x.Key == "" {
			t.Errorf("the example data is not complete: %+v", x)
		}
		var cost float64
		if err := w.DB(t).QueryRow("SELECT coalesce(sum(cost_usd), 0) FROM task_llm_usage WHERE project_id = ?", Shop).Scan(&cost); err != nil || cost <= 0 {
			t.Errorf("the example data cost %v, %v; want more than nothing", cost, err)
		}
	})
}

// A restart keeps the data; an empty installation has no project.
func TestStartAgainAndEmpty(t *testing.T) {
	w := Start(t, Options{})
	id := w.CreateTask(t, Shop, "Say hello.", "")
	w.WaitTask(t, id, "COMPLETED")
	w.Stop()
	w.StartAgain(t)
	w.WaitTask(t, id, "COMPLETED")

	empty := Start(t, Options{Empty: true})
	if _, body := empty.Call(t, "GET", "/api/v1/projects", nil, nil); strings.Contains(body, Shop) {
		t.Errorf("an empty installation has the shop: %s", body)
	}
}
