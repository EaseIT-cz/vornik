package service

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/version"
)

// GitHub #1036 (found in production by a Community Edition operator,
// 2026-12-04): the chat key was gone after a restart, initChat failed, and
// /readyz answered "ready" for 28 hours because the chat_provider check was
// registered only when a client existed. Design 16 §8.

// pingChat is a chat provider whose reach test answers err. Only Ping is
// called; the embedded interface is never used.
type pingChat struct {
	chat.Provider
	err error
}

func (p pingChat) Ping(context.Context) error { return p.err }

func TestChatReadiness_EnabledWithoutClientFails_1036(t *testing.T) {
	ctx := context.Background()
	if chatReadinessCheck(false, nil, nil) != nil {
		t.Fatal("chat disabled and no client: want no check (a fresh install stays ready)")
	}
	initErr := errors.New("chat API key not configured: chat.api_key is empty")
	check := chatReadinessCheck(true, nil, initErr)
	if check == nil {
		t.Fatal("chat enabled with no client: want a check, got none (the #1036 defect)")
	}
	err := check(ctx)
	if err == nil || !errors.Is(err, initErr) {
		t.Fatalf("chat enabled with no client: got %v, want a failure carrying initChat's reason", err)
	}
	if err := chatReadinessCheck(true, nil, nil)(ctx); err == nil {
		t.Fatal("chat enabled, no client, no recorded reason: want a failure")
	}
	if err := chatReadinessCheck(true, pingChat{}, nil)(ctx); err != nil {
		t.Fatalf("a client whose ping answers: got %v, want ready", err)
	}
	down := errors.New("401 unauthorized")
	if err := chatReadinessCheck(true, pingChat{err: down}, nil)(ctx); !errors.Is(err, down) {
		t.Fatalf("a client whose ping fails (a wrong key): got %v, want that failure", err)
	}
}

// Each refusal of the HTTP provider names the setting and both files an
// install keeps it in, and never a value.
func TestInitChatHTTP_RefusalsNameTheSettingAndFiles_1036(t *testing.T) {
	c := &Container{Logger: zerolog.Nop()}
	for _, tc := range []struct {
		cfg  config.ChatConfig
		want string
	}{
		{config.ChatConfig{APIKey: "k", Model: "m"}, "${CHAT_ENDPOINT}"},
		{config.ChatConfig{Endpoint: "http://e", Model: "m"}, "${VORNIK_CHAT_API_KEY}"},
		{config.ChatConfig{Endpoint: "http://e", APIKey: "k"}, "${CHAT_MODEL}"},
	} {
		err := c.initChatHTTP(tc.cfg)
		if err == nil {
			t.Fatalf("%+v: want a refusal", tc.cfg)
		}
		msg := err.Error()
		for _, part := range []string{tc.want, "vornik.env", "secrets/chat.env", "restart"} {
			if !strings.Contains(msg, part) {
				t.Errorf("%q: does not name %q", msg, part)
			}
		}
	}
}

// Community Edition has no operator credential store (#971): the boot does
// not open it, and one WARN names the placeholders the environment left
// empty and where to set them. The database below does not exist, so an
// attempted read would surface as an error.
func TestBootCredentials_CommunitySkipsTheStore_1036(t *testing.T) {
	t.Setenv("SET_1036", "present")
	t.Setenv("EMPTY_1036", "")
	boot := &config.Config{Database: config.DatabaseConfig{Driver: "postgres", Host: "127.0.0.1", Port: 1, Name: "absent_1036"}}
	got := storedCredentialsForBoot(context.Background(), boot, t.TempDir()+"/config.yaml", version.EditionCommunity, []string{"EMPTY_1036", "SET_1036"})
	if !got.community || got.err != nil || len(got.found) != 0 {
		t.Fatalf("community boot: got community=%v err=%v found=%d, want the store left closed", got.community, got.err, len(got.found))
	}
	if strings.Join(got.empty, ",") != "EMPTY_1036" {
		t.Fatalf("empty placeholders: got %v, want [EMPTY_1036]", got.empty)
	}

	var buf bytes.Buffer
	c := &Container{Logger: zerolog.New(&buf)}
	c.logBootCredentials(got, nil)
	line := buf.String()
	for _, part := range []string{`"level":"warn"`, "EMPTY_1036", "vornik.env", "secrets/*.env"} {
		if !strings.Contains(line, part) {
			t.Errorf("community boot line %q does not contain %q", line, part)
		}
	}
	if strings.Contains(line, "credential store could not be read") || strings.Contains(line, "SET_1036") {
		t.Errorf("community boot line %q mentions the store or a set name", line)
	}

	buf.Reset()
	c.logBootCredentials(bootCredentials{community: true, names: []string{"SET_1036"}}, nil)
	if buf.Len() != 0 {
		t.Errorf("community boot with nothing empty logged %q, want nothing", buf.String())
	}
}

// The store is skipped exactly when the build is not stamped Enterprise: the
// same fail-safe contract every Enterprise capability already follows
// (Makefile build-enterprise; version.NormalizeEdition). An unstamped
// Enterprise build is not silent about it: the boot WARN names every
// placeholder the environment left empty (review 997a F2).
func TestBootCredentials_EditionDecidesTheStore_1036(t *testing.T) {
	t.Setenv("EMPTY_ED_1036", "")
	configPath := t.TempDir() + "/config.yaml"
	boot := &config.Config{Database: config.DatabaseConfig{Driver: "postgres", Host: "127.0.0.1", Port: 1, Name: "absent_1036"}}
	for edition, wantCommunity := range map[string]bool{"": true, "community": true, "junk": true, "enterprise": false} {
		got := storedCredentialsForBoot(context.Background(), boot, configPath, edition, []string{"EMPTY_ED_1036"})
		if got.community != wantCommunity {
			t.Errorf("edition %q: community=%v, want %v", edition, got.community, wantCommunity)
		}
		if wantCommunity && strings.Join(got.empty, ",") != "EMPTY_ED_1036" {
			t.Errorf("edition %q: empty=%v, want the empty name listed for the WARN", edition, got.empty)
		}
		if !wantCommunity && got.err == nil {
			t.Errorf("edition %q: want the store attempted (and failing on the absent store key)", edition)
		}
	}
}
