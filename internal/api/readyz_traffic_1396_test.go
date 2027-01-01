package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

// GitHub #1396 (2026-12-25): with the model provider down, /readyz says 503,
// and the Helm chart used it to decide whether a pod gets traffic. Nobody could
// open the console or approve anything until the provider was back.
func TestReadyz_ForTraffic_LeavesOutTheOutsideProvider_1396(t *testing.T) {
	down := func(context.Context) error { return errors.New("down") }
	up := func(context.Context) error { return nil }
	for name, c := range map[string]struct {
		relay         func(context.Context) error
		drain         bool
		all, fortraff int
	}{
		"only the provider is down": {up, false, 503, 200},
		"an own part is down too":   {down, false, 503, 503},
		"the daemon stops":          {up, true, 503, 503},
	} {
		s := NewServer(WithLogger(zerolog.Nop()), WithReadinessCheck("relay_upstream", c.relay), WithProviderReadinessCheck("chat_provider", down))
		s.SetDraining(c.drain)
		h := NewRouter(s, minimalConfigForReadyz()).Handler()
		for path, want := range map[string]int{"/readyz": c.all, "/readyz?for=traffic": c.fortraff, "/health/ready?for=traffic": c.fortraff} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != want {
				t.Errorf("%s, %s: HTTP %d, want %d: %s", name, path, rec.Code, want, rec.Body)
			}
			if strings.Contains(path, "traffic") && strings.Contains(rec.Body.String(), "chat_provider") {
				t.Errorf("%s, %s: lists a check it did not run: %s", name, path, rec.Body)
			}
		}
	}
}

func TestHelmChart_AsksForTraffic_1396(t *testing.T) {
	files, err := filepath.Glob("../../deployments/helm/vornik/templates/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	probe := regexp.MustCompile(`readinessProbe:\s+httpGet:\s+path: (\S+)`)
	found := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range probe.FindAllStringSubmatch(string(b), -1) {
			found++
			if m[1] != "/readyz?for=traffic" {
				t.Errorf("%s: the readiness probe asks %s, so an outage of the model provider takes the pod out of service", filepath.Base(f), m[1])
			}
		}
	}
	if found != 4 {
		t.Errorf("%d readiness probes of the daemon found, want 4 (single pod, UI, worker, webhook)", found)
	}
}
