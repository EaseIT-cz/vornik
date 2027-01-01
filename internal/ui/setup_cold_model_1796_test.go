package ui

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

// GitHub #1796 (found at review): the daemon now gives a local model 3 minutes
// to load for the "Say hello" check, so the page must wait longer than that.
func TestSetupJS1796_ThePageWaitsForTheDaemon(t *testing.T) {
	js, err := os.ReadFile("static/setup.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`setup/health', \{[^\n]*timeout\((\d+)\)`).FindSubmatch(js)
	if m == nil {
		t.Fatal("the health check has no time limit")
	}
	if ms, _ := strconv.Atoi(string(m[1])); ms <= 180_000 {
		t.Errorf("the page gives up after %d ms, the daemon after 180000", ms)
	}
}
