package api

// A blank embedding key reuses the key already saved for the same model
// service (GitHub #1182; installation-onboarding-guide-design.md, Amendment
// 2026-12-23).

import (
	"net/url"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/integrations/dialguard"
	"vornik.io/vornik/internal/onboarding"
)

// The values of embedding_key_source.
const (
	embeddingKeyTyped  = "typed"
	embeddingKeyMemory = "memory"
	embeddingKeyChat   = "chat"
	embeddingKeyNone   = "none"
)

// resolveSetupEmbeddingKey fills a blank embedding key in p from what is
// saved on disk and says where the key came from. The saved memory key is
// tried first, then the chat key, and each only when the proposed endpoint
// has the origin that key was saved for: a key never goes to another host.
// Disk, not the running config: chat may have been saved a moment ago and
// wait for the restart.
func (s *Server) resolveSetupEmbeddingKey(p *onboarding.MemoryConfigProposal) string {
	if !p.Enabled || p.KeywordOnly || strings.EqualFold(strings.TrimSpace(p.EmbeddingProvider), "bedrock") {
		return ""
	}
	if strings.TrimSpace(p.EmbeddingAPIKey) != "" {
		return embeddingKeyTyped
	}
	content, err := os.ReadFile(s.setupConfigPath)
	if err != nil {
		return embeddingKeyNone
	}
	var saved struct {
		Chat struct {
			Endpoint string `yaml:"endpoint"`
			APIKey   string `yaml:"api_key"`
		} `yaml:"chat"`
		Memory struct {
			Endpoint string `yaml:"embedding_endpoint"`
			APIKey   string `yaml:"embedding_api_key"`
		} `yaml:"memory"`
	}
	if yaml.Unmarshal(content, &saved) != nil {
		return embeddingKeyNone
	}
	for _, c := range []struct{ source, endpoint, key string }{
		{embeddingKeyMemory, saved.Memory.Endpoint, saved.Memory.APIKey},
		{embeddingKeyChat, saved.Chat.Endpoint, saved.Chat.APIKey},
	} {
		if !sameModelService(p.EmbeddingEndpoint, config.ExpandSaved(s.setupConfigPath, c.endpoint)) {
			continue
		}
		key := strings.TrimSpace(config.ExpandSaved(s.setupConfigPath, c.key))
		// A secret:// reference is resolved at load, not here.
		if key != "" && !strings.HasPrefix(key, "secret://") {
			p.EmbeddingAPIKey = key
			return c.source
		}
	}
	return embeddingKeyNone
}

// sameModelService reports whether two endpoints are the same http(s) origin.
// An address that does not parse, or carries user info, matches nothing.
func sameModelService(a, b string) bool {
	ua, okA := modelServiceURL(a)
	ub, okB := modelServiceURL(b)
	return okA && okB && dialguard.SameOrigin(ua, ub)
}

func modelServiceURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Hostname() == "" {
		return nil, false
	}
	return u, strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
}
