package forge

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLastBytes1344(t *testing.T) {
	_, err := lastBytes(strings.NewReader(strings.Repeat("x", 100)), 99, 10)
	require.ErrorContains(t, err, "longer than")
	end, err := lastBytes(strings.NewReader("0123456789"), 99, 3)
	require.NoError(t, err)
	require.Equal(t, "789", string(end))
}
