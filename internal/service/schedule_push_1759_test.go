package service

import (
	"context"
	"encoding/json"
	"testing"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/api"
)

// GitHub #1759: the doctor's push_credential_not_sent reads the approved
// schedules' push targets, and only those: a definition changed after the
// approval does not run, so it pushes nothing.
func TestApprovedSchedulePushes_1759(t *testing.T) {
	f := newAgentAdminFixture(t)
	ctx := context.Background()
	f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Money"})
	f.do(agentadmin.VerbDefineSwarm, agentadmin.DefineSwarmInput{Slug: "finance", Roles: []agentadmin.RoleInput{
		{Name: "reader", Instructions: "Read.", Tools: []string{"file_write"}}}})
	res := f.do(agentadmin.VerbDefineWorkflow, agentadmin.DefineWorkflowInput{Project: "finance", Slug: "summary", Purpose: "monthly summary",
		Steps:  []agentadmin.StepInput{{Name: "sum", Role: "reader", Instructions: "Summarise the month."}},
		Inputs: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"month":{"enum":["current","previous"]}}}`),
		Egress: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"total":{"type":"number"}}}`),
		Schedule: &agentadmin.ScheduleInput{Cron: "0 8 1 * *", Timezone: "UTC", Inputs: json.RawMessage(`{"month":"previous"}`),
			Notify: &agentadmin.ScheduleNotifyInput{URL: "https://push.example/hook", Credential: "HA_PUSH"}}})
	if res.Effect != agentadmin.EffectAwaiting {
		t.Fatalf("define_workflow: %+v", res)
	}
	f.approve(res)
	f.svc.bg.Wait()

	got, err := f.c.approvedSchedulePushes(ctx)
	want := api.SchedulePush{ProjectID: "hermes--finance", URL: "https://push.example/hook", TokenFrom: "secret://hermes/HA_PUSH"}
	if err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("approved push targets: %+v, %v", got, err)
	}

	f.c.Registry.GetWorkflow("hermes--finance--summary").Broker.Schedule.Notify.URL = "http://other.example/hook"
	if got, err = f.c.approvedSchedulePushes(ctx); err != nil || len(got) != 0 {
		t.Fatalf("a schedule that is not the approved one: %+v, %v", got, err)
	}
}
