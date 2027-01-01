package registry

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWarnStrictAuthWithoutTrustedServers1647(t *testing.T) {
	strictNoTrusted := &Project{ID: "a-strict"}
	strictNoTrusted.Email.VerifyInboundAuth = true
	strictNoTrusted.Email.AuthPolicy = "strict"
	strictNoTrusted.Email.TrustedAuthServers = []string{"  "}
	strictWithTrusted := &Project{ID: "b-trusted"}
	strictWithTrusted.Email.VerifyInboundAuth = true
	strictWithTrusted.Email.AuthPolicy = "strict"
	strictWithTrusted.Email.TrustedAuthServers = []string{"mx.example.com"}
	relaxedNoTrusted := &Project{ID: "c-relaxed"}
	relaxedNoTrusted.Email.VerifyInboundAuth = true
	relaxedNoTrusted.Email.AuthPolicy = "relaxed"
	offStrict := &Project{ID: "d-off"}
	offStrict.Email.AuthPolicy = "strict"

	var buf bytes.Buffer
	WarnStrictAuthWithoutTrustedServers(zerolog.New(&buf), []*Project{strictWithTrusted, relaxedNoTrusted, offStrict, strictNoTrusted, nil})
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	require.Len(t, lines, 1, buf.String())
	assert.Contains(t, lines[0], `"project":"a-strict"`)
	assert.Contains(t, lines[0], "trusted_auth_servers")

	assert.Equal(t, []string{"a-strict"}, StrictAuthUntrustedProjects([]*Project{strictWithTrusted, strictNoTrusted, relaxedNoTrusted, nil}))
}
