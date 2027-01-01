package config

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// A misspelt value must not turn the download on or off by accident.
func TestAgentImageUpdate(t *testing.T) {
	for value, ok := range map[string]bool{"": true, "auto": true, "off": true, "false": false, "no": false, "Off": false} {
		c := DefaultConfig()
		c.API.AuthEnabled = false
		require.NoError(t, yaml.Unmarshal([]byte("runtime:\n  agent_image_update: "+value+"\n"), c), value)
		if err := c.Validate(); ok {
			require.NoError(t, err, value)
		} else {
			require.ErrorContains(t, err, "agent_image_update", value)
		}
	}
}
