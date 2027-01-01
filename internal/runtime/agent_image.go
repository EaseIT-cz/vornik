package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/agentimage"
)

// AgentImageStore is the daemon's image store for agentimage.Ensure. Every
// command goes through spawn.PodmanControl.
func (m *Manager) AgentImageStore() agentimage.Store { return agentImageStore{m} }

type agentImageStore struct{ m *Manager }

func (s agentImageStore) Inspect(ctx context.Context, ref string) (agentimage.Image, error) {
	out, err := s.m.inspectImage(ctx, ref, agentimage.InspectFormat)
	if errors.Is(err, errImageNotLocal) {
		return agentimage.Image{}, nil
	}
	if err != nil {
		return agentimage.Image{}, err
	}
	// The answer is the last line: podman's warnings share its output.
	return agentimage.Parse([]byte(out[strings.LastIndexByte(out, '\n')+1:]))
}

func (s agentImageStore) Pull(ctx context.Context, ref string) error {
	return s.m.pullImage(ctx, ref)
}

func (s agentImageStore) Tag(ctx context.Context, source, target string) error {
	if out, err := s.m.podman(ctx, "tag", source, target); err != nil {
		return fmt.Errorf("podman tag: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
