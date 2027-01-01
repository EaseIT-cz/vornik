package fixitdoctor

import (
	"context"
	"testing"
)

// GitHub #1440: who may take an action follows from its kind. The table names
// every declared kind, so a new one fails here until somebody decides whose it
// is; until then the dispatcher refuses it.
func TestAuthority1440_EveryKindHasItsRule(t *testing.T) {
	type may struct{ member, credentials, configuration bool }
	want := map[ActionKind]may{
		ActionKindConfigApply:        {false, false, true},
		ActionKindConfigApplyGate:    {false, false, true},
		ActionKindRoleSetting:        {false, false, true},
		ActionKindSetSecret:          {false, true, false},
		ActionKindRetryTask:          {true, true, true},
		ActionKindReprobeIntegration: {true, true, true},
		ActionKindLinkOut:            {true, true, true},
		"run_shell":                  {},
		"":                           {},
	}
	for _, kind := range allActionKinds {
		if _, ok := want[kind]; !ok {
			t.Errorf("%s has no rule in this table", kind)
		}
	}
	for kind, w := range want {
		got := may{
			(Authority{}).Refusal(kind) == "",
			(Authority{Credentials: true}).Refusal(kind) == "",
			(Authority{Configuration: true}).Refusal(kind) == "",
		}
		if got != w {
			t.Errorf("%q: member, credentials, configuration = %v, want %v", kind, got, w)
		}
	}
}

// A member's click on an administrator's action is counted, so an operator
// sees the attempts, and reaches no pipeline.
func TestAuthority1440_ARefusedClickIsCounted(t *testing.T) {
	svc, _, sid := newDispatchTestService(t, testRef, []ProposedAction{{Kind: ActionKindConfigApply, Label: "x", Params: map[string]string{"key": "a.b", "value": "c"}}})
	pipe := &fakeConfigProposalPipeline{}
	svc.ConfigProposals = pipe
	res, err := svc.Dispatch(context.Background(), sid, "op-1", 0, "", Authority{Credentials: true})
	if err != nil || res.Result != ActionResultRejected || len(pipe.fileCalls) != 0 {
		t.Fatalf("result %+v, error %v, filed %v", res, err, pipe.fileCalls)
	}
	if got := testutilCounterTotal(t, svc.Metrics.GuardrailHitsTotal, GuardrailReasonNotAllowed); got != 1 {
		t.Errorf("not_allowed count = %v, want 1", got)
	}
}
