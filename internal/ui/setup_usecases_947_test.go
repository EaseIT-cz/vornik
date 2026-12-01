package ui

// #947: on a quickstart install the personal-assistant card created project
// "assistant" from personal-assistant, whose swarm file the installer had
// already seeded for assistant-project: 409 FILE_EXISTS, then a dispatcher
// pinned to a project that was not loaded (measured on a clean Fedora 45 VM,
// 2026-11-28). The card now uses the id the installer ships.
// Design: installation-onboarding-guide-design.md, Amendment 2026-11-28 (#947).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
	"vornik.io/vornik/internal/registry"
)

func personalAssistantCase(t *testing.T, s *Server) SetupUseCase {
	t.Helper()
	for _, c := range s.setupUseCases("") {
		if c.Slug == "personal-assistant" {
			return c
		}
	}
	t.Fatal("no personal-assistant use case")
	return SetupUseCase{}
}

func TestSetupUseCases947_ThePersonalAssistantIsTheSeededProject(t *testing.T) {
	c := personalAssistantCase(t, NewServer())
	seeded := filepath.Join("..", "..", "configs", "projects", c.ProjectID+".yaml")
	if _, err := os.Stat(seeded); err != nil {
		t.Fatalf("the personal-assistant card names project %q, but the installer seeds no %s: on a quickstart install the card collides with the seeded project", c.ProjectID, seeded)
	}
}

// seededAssistantRegistry is the registry a quickstart install loads for its
// personal assistant: the shipped project file under its own id.
func seededAssistantRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"projects", "swarms", "workflows"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"projects/assistant-project.yaml": "projectId: assistant-project\ndisplayName: General-Purpose Assistant with Memory\nswarmId: assistant-swarm\ndefaultWorkflowId: assistant-workflow\n",
		"swarms/assistant-swarm.md":       "---\nswarmId: assistant-swarm\nleadRole: dispatcher\nroles:\n  - name: dispatcher\n    runtime:\n      image: noop:dispatcher\n---\n",
		"workflows/assistant-workflow.md": "---\nworkflowId: assistant-workflow\nentrypoint: dispatch\nsteps:\n  dispatch:\n    type: agent\n    role: dispatcher\n    prompt: \"route chat\"\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n",
	}
	for rel, body := range files {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reg := registry.New()
	if err := reg.Load(root); err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestSetupUseCases947_ALoadedSeedOnlyPinsTheDispatcher(t *testing.T) {
	cfg := &config.Config{}
	cfg.Chat.Enabled, cfg.Chat.Provider, cfg.Chat.Endpoint, cfg.Chat.APIKey, cfg.Chat.Model = true, "http", "http://chat.example/v1", "sk-live", "gpt-live"
	body := renderSetup758(t, NewServer(WithOnboardingDetector(onboarding.Detector{Config: cfg}), WithProjectRegistry(seededAssistantRegistry(t))))
	want := `data-use-case="assistant" data-slug="personal-assistant" data-project="assistant-project"`
	i := strings.Index(body, want)
	if i < 0 {
		t.Fatalf("the personal-assistant card does not name the seeded project; want markup %s", want)
	}
	if !strings.Contains(body[i:i+300], `data-loaded="1"`) {
		t.Errorf("with the seeded project loaded, the card is not marked loaded, so the page would create it again:\n%s", body[i:i+300])
	}
}
