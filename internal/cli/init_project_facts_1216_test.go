package cli

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// The facts are read without config.Load, which parses os.Args and registers
// process-global flags: in the test binary that pinned the config path, so
// later integration tests loaded the installed config and its database
// password (found at: integration, the batch gate's Postgres lane,
// 2026-12-21). Each call follows VORNIK_CONFIG, and no flag is registered.
func TestCLITemplateFactsFollowTheConfigAndRegisterNoFlags_1216(t *testing.T) {
	dir := t.TempDir()
	with := filepath.Join(dir, "with.yaml")
	without := filepath.Join(dir, "without.yaml")
	if err := os.WriteFile(with, []byte("mcp:\n  servers:\n    - name: scraper\n      transport: sse\n      url: http://127.0.0.1:8787/sse\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(without, []byte("server:\n  address: \":8080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	flagsBefore := 0
	flag.VisitAll(func(*flag.Flag) { flagsBefore++ })
	t.Setenv("VORNIK_CONFIG", with)
	if !cliTemplateFacts().Scraper {
		t.Fatal("the config registers the scraper, the facts say not")
	}
	t.Setenv("VORNIK_CONFIG", without)
	if cliTemplateFacts().Scraper {
		t.Fatal("the facts kept an earlier config")
	}
	// Other tests in this binary may have registered flags already; this
	// call must add none.
	flagsAfter := 0
	flag.VisitAll(func(*flag.Flag) { flagsAfter++ })
	if flagsAfter != flagsBefore {
		t.Fatalf("reading the facts registered %d process-global flag(s)", flagsAfter-flagsBefore)
	}
}
