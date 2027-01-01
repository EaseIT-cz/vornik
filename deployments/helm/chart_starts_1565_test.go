// Package helm holds the chart's tests.
package helm

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/config"
)

const (
	keyA = "0123456789abcdef0123456789abcdef"
	keyB = "abcdef0123456789abcdef0123456789"
)

type object struct {
	Kind     string
	Metadata struct{ Name string }
	Data     map[string]string
	String   map[string]string `yaml:"stringData"`
	Spec     struct {
		Template struct {
			Spec struct {
				Volumes []struct {
					Name      string
					ConfigMap struct{ Name string } `yaml:"configMap"`
				}
				Containers []struct {
					VolumeMounts []struct {
						Name      string
						MountPath string `yaml:"mountPath"`
					} `yaml:"volumeMounts"`
					Env []struct {
						Name, Value string
						ValueFrom   struct {
							SecretKeyRef struct{ Key string } `yaml:"secretKeyRef"`
						} `yaml:"valueFrom"`
					}
				}
			}
		}
	}
}

// render runs helm. Without helm the test is skipped, except where
// VORNIK_REQUIRE_HELM is set: CI sets it, so a skip there is a failure.
func render(t *testing.T, args ...string) (string, error) {
	t.Helper()
	bin, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("VORNIK_REQUIRE_HELM") != "" {
			t.Fatal("helm is not installed and VORNIK_REQUIRE_HELM is set")
		}
		t.Skip("helm is not installed: the chart was NOT examined")
	}
	// The oldest Kubernetes the chart accepts: without it helm assumes a
	// version of its own, 1.20 for one built with go install, as on CI.
	base := []string{"template", "vornik", "vornik", "--kube-version", "1.24.0", "--set", "secrets.dbPassword=db-password"}
	out, err := exec.Command(bin, append(append(base, projectFiles...), args...)...).CombinedOutput()
	return string(out), err
}

// projectFiles are the project files the guide installs with.
var projectFiles = []string{
	"--set-file", "registry.projects.dev-project=../../configs/projects/dev-project.yaml",
	"--set-file", "registry.swarms.dev-swarm=../../configs/swarms/dev-swarm.md",
	"--set-file", "registry.workflows.adaptive=../../configs/workflows/adaptive.md",
	"--set-file", "registry.workflows.dev-pipeline=../../configs/workflows/dev-pipeline.md",
	"--set-file", "registry.workflows.simple-workflow=../../configs/workflows/simple-workflow.md",
}

// GitHub #1565: every pod of the chart refused to start on the defaults, since
// the keys in the Secret reached none of them. Each node's configuration is
// loaded here by the daemon's own loader, with the environment its pod gets.
func TestChart1565_EveryNodeStarts(t *testing.T) {
	keys := []string{"--set-string", `secrets.apiKeys=["` + keyA + `"\,"` + keyB + `"]`, "--set", "chat.endpoint=http://model.example/v1"}
	cluster := append([]string{"--set", "cluster.enabled=true", "--set", "cluster.mtls.secretName=relay"}, keys...)
	for name, tc := range map[string]struct {
		args []string
		want map[string]bool // node name: does it hold keys
	}{
		"single":  {keys, map[string]bool{"vornik": true}},
		"cluster": {cluster, map[string]bool{"vornik-ui": true, "vornik-worker": true, "vornik-webhook": false}},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, tc.args...)
			if err != nil {
				t.Fatalf("helm template: %v\n%s", err, out)
			}
			objects := parse(t, out)
			configs, secret := map[string]string{}, map[string]string{}
			for _, o := range objects {
				if o.Kind == "ConfigMap" {
					configs[o.Metadata.Name] = o.Data["config.yaml"]
				}
				if o.Kind == "Secret" {
					secret = o.String
				}
			}
			examined := 0
			for _, o := range objects {
				var doc string
				for _, v := range o.Spec.Template.Spec.Volumes {
					if v.Name == "config" {
						doc = configs[v.ConfigMap.Name]
					}
				}
				if doc == "" {
					continue // not a daemon
				}
				examined++
				t.Run(o.Metadata.Name, func(t *testing.T) {
					withKeys, known := tc.want[strings.Replace(o.Metadata.Name, "vornik-vornik-", "vornik-", 1)]
					if !known {
						t.Fatalf("a node this test does not know; have %v", tc.want)
					}
					held, secrets := false, 0
					for _, e := range o.Spec.Template.Spec.Containers[0].Env {
						value := e.Value
						if k := e.ValueFrom.SecretKeyRef.Key; k != "" {
							value = secret[k]
							held = held || k == "apiKeys"
							secrets++
						}
						t.Setenv(e.Name, value)
					}
					path := filepath.Join(t.TempDir(), "config.yaml")
					if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
						t.Fatal(err)
					}
					cfg, err := config.LoadFromPath(path)
					if err != nil {
						t.Fatalf("the daemon refuses its configuration: %v", err)
					}
					if held != withKeys || cfg.API.AuthEnabled != withKeys {
						t.Fatalf("holds keys %v, login %v; want both %v", held, cfg.API.AuthEnabled, withKeys)
					}
					if withKeys && (!cfg.Admin.IsAdminKey(keyA) || !cfg.Admin.IsAdminKey(keyB) || len(cfg.API.APIKeys) != 2) {
						t.Fatalf("%d keys arrived, and not both open the admin pages", len(cfg.API.APIKeys))
					}
					// Agents hold per-task keys that only the daemon's proxy accepts.
					if cfg.Runtime.RunAsUser != "" && (cfg.Runtime.AgentLLM.Endpoint != "http://host.containers.internal:8080/api/v1" || cfg.Runtime.UserNSMode != "keep-id") {
						t.Fatalf("agents get endpoint %q and user namespace %q", cfg.Runtime.AgentLLM.Endpoint, cfg.Runtime.UserNSMode)
					}
					// A role without a network has only this way to the daemon (GitHub #1577).
					if runs := config.ResolveNodeProfile(cfg.Node).RunWorkers; runs != (cfg.DaemonSocketPath() != "") {
						t.Fatalf("runs agents %v, socket %q", runs, cfg.DaemonSocketPath())
					}
					if withKeys && !cfg.Chat.Enabled {
						t.Fatal("chat.endpoint is set and the model client is off: every agent call fails")
					}
					if !withKeys && secrets != 0 {
						t.Fatalf("a webhook node in the DMZ gets %d values of the Secret, want none", secrets)
					}
					if !withKeys && cfg.Database.Driver != "sqlite" {
						t.Fatalf("a webhook node looks for a %s database", cfg.Database.Driver)
					}
				})
			}
			if examined != len(tc.want) {
				t.Fatalf("%d nodes examined, want %d", examined, len(tc.want))
			}
		})
	}
}

// Without keys the install stops with a reason, not with pods that never start.
func TestChart1565_NoKeysIsRefusedAtInstall(t *testing.T) {
	out, err := render(t)
	if err == nil || !strings.Contains(out, "secrets.apiKeys is required") {
		t.Fatalf("err %v, output ends %q", err, out[max(0, len(out)-300):])
	}
	if out, err := render(t, "--set", "api.authEnabled=false"); err != nil {
		t.Fatalf("with the login off no key is needed: %v\n%s", err, out)
	}
}

// The node's Podman looks for a task's files on the node, so no agent ever
// started in this mode. A values file that still asks for it is told so.
func TestChart1565_TheHostSocketModeIsRefused(t *testing.T) {
	out, err := render(t, "--set-string", `secrets.apiKeys=["`+keyA+`"]`, "--set", "runtimeMode=host-socket")
	if err == nil || !strings.Contains(out, `only "privileged" works`) {
		t.Fatalf("err %v, output ends %q", err, out[max(0, len(out)-300):])
	}
}

func parse(t *testing.T, out string) []object {
	t.Helper()
	var objects []object
	for dec := yaml.NewDecoder(strings.NewReader(out)); ; {
		var o object
		err := dec.Decode(&o)
		if errors.Is(err, io.EOF) {
			return objects
		}
		if err != nil {
			t.Fatal(err)
		}
		objects = append(objects, o)
	}
}
