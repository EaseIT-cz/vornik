package architecture

// GitHub #1381, testing design 19 §18.2: what the end-to-end lanes stand in
// for (a podman that isolates nothing, a scripted model, a made-up sign-in)
// must not be in a program a customer runs.

import (
	"strings"
	"testing"
)

func TestNoProgramLinksEndToEndTestCode(t *testing.T) {
	root := moduleRoot(t)
	module := testEnvModule(t, root)
	underTest := func(pkg string, tags ...string) (found []string) {
		for _, dep := range depsGoList(t, root, append(tags, "-deps", pkg)...) {
			if strings.HasPrefix(dep, module+"/test/") {
				found = append(found, dep)
			}
		}
		return found
	}
	mains := depsGoList(t, root, "./cmd/...")
	requireExamined(t, "test-code law", "mains under cmd/", len(mains), 3)
	for _, main := range mains {
		if found := underTest(main); len(found) > 0 {
			t.Errorf("%s links %v: test code stays under test/", main, found)
		}
	}
	// The law above can see such a link: the base itself has one.
	if len(underTest(module+"/test/e2e/testbed", "-tags", "e2e_http")) < 2 {
		t.Error("test/e2e/testbed links no other package of test/: the check examines nothing")
	}
	// And without a lane's tag the base has no Go file at all, so even a
	// mistaken import of it does not build.
	for _, line := range depsGoList(t, root, "-e", "-f", `{{.ImportPath}} {{len .GoFiles}}`,
		"./test/e2e/testbed", "./test/e2e/testbed/fakepodman") {
		if !strings.HasSuffix(line, " 0") {
			t.Errorf("%s Go files without a lane's build tag, want 0", line)
		}
	}
}
