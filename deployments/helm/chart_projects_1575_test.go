package helm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1575, found on a real Kubernetes on 2026-12-27: no pod started. The
// chart named swarms and workflows ".yaml", which the daemon does not read, and
// gave a webhook node no swarms. Here the project files of every node are laid
// out as its pod mounts them and loaded by the daemon's own loader.
func TestChart1575_EveryNodeReadsItsProjectFiles(t *testing.T) {
	keys := []string{"--set-string", "secrets.apiKeys[0]=" + keyA}
	for name, tc := range map[string]struct {
		args  []string
		nodes int
	}{
		"single":  {keys, 1},
		"cluster": {append([]string{"--set", "cluster.enabled=true", "--set", "cluster.mtls.secretName=mtls"}, keys...), 3},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, tc.args...)
			if err != nil {
				t.Fatalf("helm template: %v\n%s", err, out)
			}
			objects := parse(t, out)
			files := map[string]map[string]string{}
			for _, o := range objects {
				if o.Kind == "ConfigMap" {
					files[o.Metadata.Name] = o.Data
				}
			}
			nodes := 0
			for _, o := range objects {
				pod := o.Spec.Template.Spec
				dir, daemon := t.TempDir(), false
				for _, c := range pod.Containers {
					for _, m := range c.VolumeMounts {
						daemon = daemon || m.Name == "config"
						folder, isProjectFolder := strings.CutPrefix(m.MountPath, "/etc/vornik/configs/")
						if !isProjectFolder {
							continue
						}
						if err := os.Mkdir(filepath.Join(dir, folder), 0o700); err != nil {
							t.Fatal(err)
						}
						for _, v := range pod.Volumes {
							if v.Name != m.Name {
								continue
							}
							for file, text := range files[v.ConfigMap.Name] {
								if err := os.WriteFile(filepath.Join(dir, folder, file), []byte(text), 0o600); err != nil {
									t.Fatal(err)
								}
							}
						}
					}
				}
				if !daemon {
					continue
				}
				nodes++
				r := registry.New()
				if err := r.Load(dir); err != nil {
					t.Errorf("%s: %v", o.Metadata.Name, err)
				}
				if p, s, w := len(r.ListProjects()), len(r.ListSwarms()), len(r.ListWorkflows()); p != 1 || s != 1 || w != 3 {
					t.Errorf("%s reads %d projects, %d swarms and %d workflows; want 1, 1 and 3", o.Metadata.Name, p, s, w)
				}
			}
			if nodes != tc.nodes {
				t.Errorf("%d nodes examined, want %d", nodes, tc.nodes)
			}
		})
	}
}

// Without project files the install stops with a reason, not with pods that
// never start.
func TestChart1575_NoProjectFilesIsRefusedAtInstall(t *testing.T) {
	kept := projectFiles
	projectFiles = nil
	defer func() { projectFiles = kept }()
	out, err := render(t, "--set-string", "secrets.apiKeys[0]="+keyA)
	if err == nil || !strings.Contains(out, "is empty: the daemon does not start without projects") {
		t.Fatalf("err %v, output ends %q", err, out[max(0, len(out)-300):])
	}
}
