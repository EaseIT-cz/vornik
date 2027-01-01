package helm

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// GitHub #1574: in a cluster the ingress pointed at a service that exists only
// without one, so every request ended in 503, and nothing sent the console's
// API calls to a node that serves them.
func TestChart1574_TheIngressReachesTheNodesThatAnswer(t *testing.T) {
	base := []string{"--set-string", "secrets.apiKeys[0]=" + keyA, "--set", "ingress.enabled=true"}
	cluster := append([]string{"--set", "cluster.enabled=true", "--set", "cluster.mtls.secretName=mtls"}, base...)
	const worker = "vornik-worker"
	api := map[string]string{"/api": worker, "/v1": worker, "/a2a": worker, "/.well-known/agent.json": worker, "/ui/tasks": worker, "/ui/executions": worker, "/ui/artifacts": worker, "/ui/projects": worker, "/ui/mcp": worker, "/ui/admin": worker}
	with := func(root string) map[string]string {
		m := map[string]string{"/": root}
		for k, v := range api {
			m[k] = v
		}
		return m
	}
	for name, tc := range map[string]struct {
		args []string
		want map[string]string // path: service
	}{
		"single":             {base, map[string]string{"/": "vornik"}},
		"cluster":            {cluster, with("vornik-ui")},
		"cluster without ui": {append([]string{"--set", "cluster.ui.enabled=false"}, cluster...), with(worker)},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, tc.args...)
			if err != nil {
				t.Fatalf("helm template: %v\n%s", err, out)
			}
			services, routes := map[string]bool{}, map[string]string{}
			for dec := yaml.NewDecoder(strings.NewReader(out)); ; {
				var o struct {
					Kind     string
					Metadata struct{ Name string }
					Spec     struct {
						Rules []struct {
							HTTP struct {
								Paths []struct {
									Path    string
									Backend struct{ Service struct{ Name string } }
								}
							}
						}
					}
				}
				if dec.Decode(&o) != nil {
					break
				}
				if o.Kind == "Service" {
					services[o.Metadata.Name] = true
				}
				for _, r := range o.Spec.Rules {
					for _, p := range r.HTTP.Paths {
						routes[p.Path] = p.Backend.Service.Name
					}
				}
			}
			if len(routes) != len(tc.want) {
				t.Errorf("routes: %v, want %v", routes, tc.want)
			}
			for path, service := range tc.want {
				if routes[path] != service || !services[service] {
					t.Errorf("%s goes to %q, want %q; that service exists: %v", path, routes[path], service, services[service])
				}
			}
		})
	}
}
