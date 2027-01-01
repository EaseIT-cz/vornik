package podman

import (
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/testutil/repowalk"
)

// GitHub #1564: the ui and worker nodes of cluster.compose.yaml had
// api.auth_enabled: false and published their ports on every interface. Every
// configuration that ships must ask for a key, except where nobody else can
// reach it (loopback) or there is no API to open (a webhook node).
func TestShippedConfigs1564_TheLoginIsOn(t *testing.T) {
	examined := 0
	for _, dir := range []string{".", "../docker", "../../configs", "../../packaging"} {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			t.Logf("%s is not in this edition", dir) // packaging is Enterprise only
			continue
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && repowalk.SkipDir(dir, path, d.Name()) {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".yaml") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var cfg struct {
				Node   struct{ Profile string }
				Server struct{ Address string }
				API    *struct {
					AuthEnabled *bool    `yaml:"auth_enabled"`
					APIKeys     []string `yaml:"api_keys"`
				}
			}
			if yaml.Unmarshal(data, &cfg) != nil || cfg.API == nil || cfg.Server.Address == "" {
				return nil // not a daemon configuration
			}
			examined++
			host, _, _ := net.SplitHostPort(cfg.Server.Address)
			off := cfg.API.AuthEnabled != nil && !*cfg.API.AuthEnabled // the default is on
			if off && host != "127.0.0.1" && cfg.Node.Profile != "webhook" {
				t.Errorf("%s listens on %s without a login", path, cfg.Server.Address)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if examined < 5 { // host, ui, worker, webhook, dev
		t.Fatalf("only %d daemon configurations found; the walk misses some", examined)
	}
}

// The compose file does not start without a key, and opens to the network only
// what a person or a provider calls: the console and the webhooks.
func TestClusterCompose1564_KeyAndPorts(t *testing.T) {
	compose := readCompose(t, "cluster.compose.yaml")
	if n := strings.Count(compose, "${CLUSTER_API_KEY:?"); n != 2 {
		t.Errorf("CLUSTER_API_KEY is required by %d services, want the ui and the worker", n)
	}
	for _, want := range []string{
		`"${CLUSTER_WORKER_BIND:-127.0.0.1}:${CLUSTER_WORKER_API_PORT:-8082}:8080"`,
		`"${CLUSTER_WORKER_BIND:-127.0.0.1}:${CLUSTER_WORKER_RELAY_PORT:-8443}:8443"`,
	} {
		if !strings.Contains(compose, want) {
			t.Errorf("the worker must publish as %s", want)
		}
	}
}

// GitHub #1565: found when the compose cluster was started for the first time.
// The ui and the worker refused their configuration, since the compose file
// did not pass every variable that it names; and each node mounted the shared
// files as its own (:Z), so on SELinux the last one to start shut the others out.
func TestClusterCompose1565_EveryNodeGetsWhatItReads(t *testing.T) {
	var compose struct {
		Services map[string]struct {
			Environment map[string]string
			Volumes     []string
		}
	}
	if err := yaml.Unmarshal([]byte(readCompose(t, "cluster.compose.yaml")), &compose); err != nil {
		t.Fatal(err)
	}
	mounts := map[string][]string{} // host path: mount options, one per node
	for _, node := range []string{"ui", "worker", "webhook"} {
		service := compose.Services["vornik-"+node]
		var names int
		for _, line := range strings.Split(readCompose(t, "config/"+node+".yaml"), "\n") {
			line, _, _ = strings.Cut(line, "#")
			for _, m := range regexp.MustCompile(`\$\{(\w+)\}`).FindAllStringSubmatch(line, -1) {
				names++
				if _, ok := service.Environment[m[1]]; !ok {
					t.Errorf("%s.yaml reads ${%s}, which the compose file does not pass to vornik-%s", node, m[1], node)
				}
			}
		}
		if node == "webhook" { // in the DMZ: no database, API or model key
			for name := range service.Environment {
				if strings.Contains(name, "KEY") || strings.Contains(name, "PASSWORD") || strings.Contains(name, "TOKEN") {
					t.Errorf("the webhook node is given %s", name)
				}
			}
		} else if names == 0 {
			t.Errorf("%s.yaml: no variable found; the test examines nothing", node)
		}
		for _, v := range service.Volumes {
			if parts := strings.Split(v, ":"); strings.HasPrefix(v, ".") && len(parts) == 3 {
				mounts[parts[0]] = append(mounts[parts[0]], parts[2])
			}
		}
	}
	shared := 0
	for path, options := range mounts {
		if len(options) < 2 {
			continue
		}
		shared++
		if strings.Contains(strings.Join(options, " "), "Z") {
			t.Errorf("%s is mounted by %d nodes as private (%q); use z", path, len(options), options)
		}
	}
	if shared != 2 { // the configs folder and ca.crt
		t.Errorf("%d shared mounts found, want 2", shared)
	}
}

// GitHub #1565, the first real start of the shipped cluster: what the worker
// needs to run a task. The Podman of the host does not see the worker's files;
// the full doctor as the health check was cut off at its time limit, called a
// working node unhealthy and left a container behind each time.
func TestClusterCompose1565_TheWorkerCanRunAgents(t *testing.T) {
	compose := readCompose(t, "cluster.compose.yaml")
	for _, not := range []string{"podman.sock", "CONTAINER_HOST", `"doctor"`} {
		if strings.Contains(compose, not) {
			t.Errorf("cluster.compose.yaml contains %s", not)
		}
	}
	for _, want := range []string{
		"cluster-worker-containers:/var/lib/containers", "privileged: true",
		"AGENT_LLM_ENDPOINT: ${AGENT_LLM_ENDPOINT:-http://host.containers.internal:8080/api/v1}",
		"VORNIK_EULA_ACCEPTED_HASH: ${VORNIK_EULA_ACCEPTED_HASH:-}",
	} {
		if !strings.Contains(compose, want) {
			t.Errorf("cluster.compose.yaml lacks %q", want)
		}
	}
	worker := readCompose(t, "config/worker.yaml")
	for _, want := range []string{`run_as_user: "1000:1000"`, `userns_mode: "keep-id"`, "unix_socket: "} { // the socket: GitHub #1577
		if !strings.Contains(worker, want) {
			t.Errorf("worker.yaml lacks %s: an agent cannot read its task, or reach the daemon without a network", want)
		}
	}
	for _, node := range []string{"ui", "worker"} {
		if !strings.Contains(readCompose(t, "config/"+node+".yaml"), "chat:\n  enabled: true") {
			t.Errorf("%s.yaml leaves the model client off", node)
		}
	}
	image, err := os.ReadFile("../docker/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	_, full, _ := strings.Cut(string(image), "AS full")
	if !strings.Contains(full, `base_hosts_file = "none"`) {
		t.Error("agents in the worker's image take host.containers.internal for the machine around it")
	}
	for _, program := range []string{"podman", "git", "wget"} {
		if !regexp.MustCompile(`(?m)^\s+` + program + ` \\$`).MatchString(full) {
			t.Errorf("the worker's image does not install %s", program)
		}
	}
}
