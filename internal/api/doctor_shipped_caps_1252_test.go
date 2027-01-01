package api

import (
	"errors"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
)

// Review of GitHub #1252: a router that inherits the example configuration's
// chat.max_tokens lowered the size of five roles in the shipped swarms, so a
// fresh install got role_output_cap warnings its own files caused.
func TestShippedRoleSizesFitTheExampleRouteCap_1252(t *testing.T) {
	raw, err := os.ReadFile("../../configs/vornik.yaml.example")
	if err != nil {
		t.Fatal(err)
	}
	var example struct {
		Chat struct {
			MaxTokens int `yaml:"max_tokens"`
		} `yaml:"chat"`
	}
	if err := yaml.Unmarshal(raw, &example); err != nil {
		t.Fatal(err)
	}
	chatCfg := config.ChatConfig{MaxTokens: example.Chat.MaxTokens}
	reg := registry.New()
	if err := reg.Load("../../configs"); err != nil {
		var ve *registry.ValidationError
		if !errors.As(err, &ve) {
			t.Fatal(err)
		}
	}
	items, examined := roleOutputCapFindings(reg.ListSwarms(), roleCapInputs{
		setup:    "setup-model",
		routeOf:  func(string) string { return "http" },
		routeCap: chatCfg.RouteMaxTokens,
	})
	if examined == 0 || example.Chat.MaxTokens == 0 {
		t.Fatalf("examined %d role models under a cap of %d: nothing was checked", examined, example.Chat.MaxTokens)
	}
	for _, line := range items {
		if strings.Contains(line, "but clamped to") {
			t.Error(line)
		}
	}
}
