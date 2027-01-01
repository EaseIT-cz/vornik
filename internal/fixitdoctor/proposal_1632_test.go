package fixitdoctor

// GitHub #1632 (found at production): asked for a proposal, the repair chat
// answered three times that it had made one. No answer carried an action, so
// nothing was proposed. Design: fix-it-doctor-design.md §5.3c.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"vornik.io/vornik/internal/version"
)

func TestPrompt1632_SaysWhatEachActionDoesAndNeeds(t *testing.T) {
	needs := map[ActionKind][]string{
		ActionKindConfigApplyGate: {"key"}, ActionKindConfigApply: {"key", "value"},
		ActionKindRoleSetting: {"role", "setting", "maxTokens", "model", "value"},
		ActionKindRetryTask:   {"task_id"}, ActionKindReprobeIntegration: {"integration_id"},
		ActionKindSetSecret: {"key"}, ActionKindLinkOut: {"url"},
	}
	ee := BuildSystemPrompt(GroundingBundle{}, version.EditionEnterprise, "")
	for _, kind := range allActionKinds {
		_, line, found := strings.Cut(ee, "- "+string(kind)+": ")
		line, _, _ = strings.Cut(line, "\n")
		if !found || len(needs[kind]) == 0 {
			t.Errorf("%s is not explained", kind)
		}
		for _, param := range needs[kind] {
			if !strings.Contains(line, param) {
				t.Errorf("%s does not name its parameter %s: %s", kind, param, line)
			}
		}
	}
	if !strings.Contains(ee, `Only an entry in "actions" proposes something.`) {
		t.Error("the prompt does not say that words propose nothing")
	}
	ce := BuildSystemPrompt(GroundingBundle{}, version.EditionCommunity, "")
	for _, not := range []string{"role_setting", "config_apply:", "Control plane"} {
		if strings.Contains(ce, not) {
			t.Errorf("a Community prompt names %q", not)
		}
	}
}

func TestRoleSetting1632_Parameters(t *testing.T) {
	for _, tc := range []struct {
		role, setting, value string
		want                 bool
	}{
		{"reviewer", "maxTokens", "65536", true}, {"reviewer", "model", "m", true},
		{"reviewer", "tools", "all", false}, {"", "model", "m", false}, {"reviewer", "model", " ", false}, {"reviewer", "", "m", false},
	} {
		if got := validActionParams(ActionKindRoleSetting, map[string]string{"role": tc.role, "setting": tc.setting, "value": tc.value}); got != tc.want {
			t.Errorf("%+v valid = %v", tc, got)
		}
	}
}

func TestAnswer1632_SaysWhatItLeftOut(t *testing.T) {
	change := ProposedAction{Kind: ActionKindConfigApply, Label: "x", Params: map[string]string{"key": "a.b", "value": "c"}}
	for name, tc := range map[string]struct {
		action   ProposedAction
		checkErr error
		kept     int
		says     string
	}{
		"possible":     {change, nil, 1, ""},
		"impossible":   {change, fmt.Errorf("%w: %s", ErrActionConflict, "There is no setting a.b."), 0, "This change cannot be proposed: There is no setting a.b."},
		"check failed": {change, errors.New("/etc/secret/path: permission denied"), 1, ""},
		"incomplete":   {ProposedAction{Kind: ActionKindConfigApply, Label: "x"}, nil, 0, "Vornik left out an action"},
		"unknown":      {ProposedAction{Kind: "run_shell", Label: "x"}, nil, 0, "Vornik left out an action"},
	} {
		t.Run(name, func(t *testing.T) {
			svc := &Service{Edition: version.EditionEnterprise, ConfigProposals: &fakeConfigProposalPipeline{checkErr: tc.checkErr}}
			env := &FixItEnvelope{Message: "I propose it.", Actions: []ProposedAction{tc.action}}
			svc.keepPossibleActions(context.Background(), testRef, env)
			if len(env.Actions) != tc.kept || !strings.Contains(env.Message, tc.says) || strings.Contains(env.Message, "permission") {
				t.Errorf("kept %d, message %q", len(env.Actions), env.Message)
			}
			if tc.says == "" && env.Message != "I propose it." {
				t.Errorf("message = %q", env.Message)
			}
		})
	}
}
