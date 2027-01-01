package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
)

// GitHub #1499. The path label carried the request path as it came, so anyone
// who reached the port, signed in or not, made a new series with each request
// (path or method), kept until the daemon restarts, and ids stood in /metrics.
// Found at: review. The real router and the real registry.
func TestMetrics1499_ARequestCannotMakeSeriesWithoutLimit(t *testing.T) {
	reg := prometheus.NewRegistry()
	router := NewRouter(NewServer(WithMetricsRegistry(reg)), &config.Config{}).Handler()
	send := func(method, path string) {
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
	}
	for i := 0; i < 1500; i++ {
		send(http.MethodGet, fmt.Sprintf("/secret%d", i))
		send(http.MethodGet, fmt.Sprintf("/api/v1/executions/secret%d", i))
		send(http.MethodGet, fmt.Sprintf("/api/v1/projects/secret%d/secret%d/secret%d/x/secret%d", i, i, i, i))
		send(fmt.Sprintf("SECRET%d", i), "/healthz")
	}
	send(http.MethodGet, "/healthz")
	send(http.MethodGet, "/api/v1/projects/family/tasks/secret/cancel")
	send(http.MethodGet, "/api/v1/projects/family/")

	families, err := reg.Gather()
	require.NoError(t, err)
	paths := map[string]bool{}
	for _, f := range families {
		if f.GetName() != "vornik_api_requests_total" {
			continue
		}
		require.Less(t, len(f.Metric), 20, "series after 6000 requests")
		for _, m := range f.Metric {
			for _, l := range m.Label {
				require.NotContains(t, strings.ToLower(l.GetValue()), "secret")
				require.NotContains(t, l.GetValue(), "family")
				if l.GetName() == "path" {
					paths[l.GetValue()] = true
				}
			}
		}
	}
	for _, want := range []string{"/healthz", "other", "/api/v1/projects/{id}", "/api/v1/projects/{id}/tasks/{id}/cancel", "/api/v1/executions/{id}"} {
		require.True(t, paths[want], "%s is missing in %v", want, paths)
	}
}
