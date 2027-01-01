package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/agentimage"
)

func TestAgentImageStore(t *testing.T) {
	var ran []string
	answer, fail := "", error(nil)
	m := &Manager{logger: zerolog.Nop(), defaultTimeout: time.Minute, execPodman: func(_ context.Context, args []string) ([]byte, error) {
		ran = append(ran, strings.Join(args, " "))
		return []byte(answer), fail
	}}
	s := m.AgentImageStore()
	answer = "WARN something\n" + `{"Id":"a1","Labels":{"org.opencontainers.image.version":"2026.12.6"},"RepoDigests":null}`
	img, err := s.Inspect(context.Background(), agentimage.Latest)
	require.NoError(t, err)
	require.Equal(t, agentimage.Image{Present: true, ID: "a1", Version: "2026.12.6"}, img)

	answer, fail = "Error: no such image", errors.New("exit status 125")
	img, err = s.Inspect(context.Background(), agentimage.Latest)
	require.NoError(t, err)
	require.False(t, img.Present)
	answer = "Error: storage is broken"
	_, err = s.Inspect(context.Background(), agentimage.Latest)
	require.Error(t, err, "unreadable is not absent")
	require.Error(t, s.Tag(context.Background(), "a", "b"))
	require.Equal(t, "tag a b", ran[len(ran)-1])
}
