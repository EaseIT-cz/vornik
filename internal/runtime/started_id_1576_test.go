package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// GitHub #1576, seen on 2026-12-27 on a Kubernetes worker without the agent
// image: podman pulled it during the run, and its messages became part of the
// container id. The start goes through the real process gate to a stand-in
// podman that prints what the real one did.
func TestStart1576_MessagesOfAPullAreNotTheContainerID(t *testing.T) {
	id := strings.Repeat("8154b165d0a0fe27", 4)
	for name, script := range map[string]string{
		"pull": `echo "Trying to pull ghcr.io/easeit-cz/vornik-agent:latest..." >&2
echo "Getting image source signatures" >&2
echo "Copying config sha256:6a338421a68118c8afbdb7f7cb8a7ea4a4a2fd62e0f6a3a7fd0b0f1c9f4b2f11" >&2
echo "Writing manifest to image destination" >&2
echo ` + id,
		"warning after the id": `echo ` + id + `
echo 'time="2026-12-27T16:00:00Z" level=warning msg="a warning"' >&2`,
	} {
		t.Run(name, func(t *testing.T) {
			podman := filepath.Join(t.TempDir(), "podman")
			if err := os.WriteFile(podman, []byte("#!/bin/sh\n[ \"$1\" = run ] || exit 0\n"+script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			m := &Manager{
				podmanPath: podman, logger: zerolog.Nop(), defaultTimeout: time.Minute, imageTimeout: time.Minute,
				imageLabelFunc: func(context.Context, string) (string, bool, error) { return "id", false, nil },
			}
			got, err := m.StartContainer(context.Background(), &ContainerConfig{
				TaskID: "t", Role: "lead", ProjectID: "p", Image: "ghcr.io/easeit-cz/vornik-agent:latest",
			})
			if err != nil || got != id {
				t.Fatalf("id %q, error %v; want %q", got, err, id)
			}
		})
	}
}
