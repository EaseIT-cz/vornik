//go:build e2e_journeys

package journeys

import (
	"sort"
	"strings"
	"testing"

	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/test/e2e/testbed"
)

// door is one address with what a write sends to it.
type door struct {
	key  string // where the source serves it
	path string // {name} stands for an id of the side that is tried
	body string // JSON when it starts with {, else a form
	why  string // why an answer other than a refusal is right
}

// bases are the routers whose pieces are ends of an address.
var bases = map[string]string{
	"apiV1ProjectsHandler":   "/api/v1/projects/{project}",
	"apiV1ExecutionsHandler": "/api/v1/executions/{execution}",
	"adminRouter":            "/ui/admin",
	"projectRouter":          "/ui/projects/{project}",
	"taskRouter":             "/ui/tasks/{asking}",
	"executionRouter":        "/ui/executions/{execution}",
	"swarmRouter":            "/ui/swarms/{team}",
	"workflowRouter":         "/ui/workflows/{plan}",
	"/reminders/":            "/ui/reminders/{reminder}",
}

// routeTable says what the source cannot: the ids in an address, and the body
// of a write that gets as far as the check of rights. A line is
//
//	route | address | body | why something else than a refusal is right
//
// or, for a route that is left out, route | - reason. A route has as many
// lines as it needs. One without a line is tried at its own address when it is
// a full pattern or a piece of a router in bases; any other fails the test.
const routeTable = `
# The API: ids in the address.
/api/v1/admin/blackbox/scorecard/ | /api/v1/admin/blackbox/scorecard/{task}
/api/v1/admin/blackbox/traces/ | /api/v1/admin/blackbox/traces/{task}
/api/v1/admin/cpc/ | /api/v1/admin/cpc/call_none
/api/v1/admin/operator-credentials/ | /api/v1/admin/operator-credentials/{secret} | {"value":"another"}
/api/v1/admin/workflow-healing/candidates/ | /api/v1/admin/workflow-healing/candidates/{candidate}
/api/v1/admin/workflow-healing/triggers/ | /api/v1/admin/workflow-healing/triggers/{trigger}
/api/v1/admin/workflow-proposals/ | /api/v1/admin/workflow-proposals/{wfproposal}
/api/v1/agent/host-approvals/ | /api/v1/agent/host-approvals/apr_none
/api/v1/doctor/features/ | /api/v1/doctor/features/composer
/api/v1/executions/ | /api/v1/executions/{execution}
/api/v1/export/ | /api/v1/export/exp_none
/api/v1/git/ | /api/v1/git/{project}.git/info/refs?service=git-upload-pack
/api/v1/git/ | /api/v1/git/{project}.git/info/refs?service=git-receive-pack
/api/v1/git/ | /api/v1/git/{project}.git/git-upload-pack
/api/v1/git/ | /api/v1/git/{project}.git/git-receive-pack
/api/v1/instincts/ | /api/v1/instincts/{instinct}
/api/v1/memory/policy/chunks/ | /api/v1/memory/policy/chunks/{chunk}
/api/v1/memory/policy/evaluations/digest/ | /api/v1/memory/policy/evaluations/digest/{chunk}
/api/v1/models/profiles/ | /api/v1/models/profiles/none/apply
/api/v1/operator/account-transitions/ | /api/v1/operator/account-transitions/{account}/recover
/api/v1/operator/accounts/ | /api/v1/operator/accounts/{account}
/api/v1/operator/journal/ | /api/v1/operator/journal/{proposal}/resolve
/api/v1/operator/proposals/ | /api/v1/operator/proposals/{proposal}
/api/v1/operators/ | /api/v1/operators/{operator} | {"key":"notes","value":"changed","rationale":"none"}
/api/v1/projects/ | /api/v1/projects/{project}
/api/v1/projects/wizard/ | /api/v1/projects/wizard/session_none/commit
/api/v1/reminders/ | /api/v1/reminders/{reminder}
/api/v1/setup/session/ | /api/v1/setup/session/session_none/validate
/api/v1/skills/ | /api/v1/skills/{skill}/rating-rollup
/api/v1/swarms/ | /api/v1/swarms/{team}
/api/v1/webhooks/ | /api/v1/webhooks/{project}/{hook} | {"id":"evt-none"}
/api/v1/workflows/ | /api/v1/workflows/{plan}
/a2a/v1/agents/ | /a2a/v1/agents/{project}/{plan}/tasks | {"message":"hello"}
/a2a/v1/agents/ | /a2a/v1/agents/{project}/{plan}/tasks/{task}

/.well-known/agent.json | - the cards of published workflows, public by design (docs/public/security-model.md)
/.well-known/agent.json/ | - as /.well-known/agent.json

# The API: a project or an id in the body or the query.
/api/v1/companion/grant | /api/v1/companion/grant | {"projectId":"{project}","clientKind":"codex","memoryRead":true}
/api/v1/companion/keys | /api/v1/companion/keys?projectId={project}
/api/v1/companion/trusts | /api/v1/companion/trusts?projectId={project}&id={key} | {"projectId":"{project}","keyId":"{companionKey}","repository":"a/b","repositoryId":1,"ref":"refs/heads/main","workflow":".github/workflows/w.yml","events":["push"],"audience":"https://e2e.example"}
/api/v1/companion/oauth/grants | /api/v1/companion/oauth/grants?project={project}
/api/v1/companion/oauth/revoke | /api/v1/companion/oauth/revoke | {"project":"{project}","key_id":"{companionKey}","client_id":"c"}
/api/v1/fixit/converse | /api/v1/fixit/converse | {"session_id":"{fixit}","message":"hello"}
/api/v1/fixit/converse | /api/v1/fixit/converse | {"failure_kind":"failed_task","failure_ref_id":"{asking}","project_id":"{project}","message":"hello"}
/api/v1/fixit/converse | /api/v1/fixit/converse | {"failure_kind":"failed_task","failure_ref_id":"{asking}","project_id":"{own}","message":"hello"}
/api/v1/internal/tool-audit | /api/v1/internal/tool-audit | {"audit_id":"audit_none","project_id":"{project}","task_id":"{task}","execution_id":"{execution}","step_id":"work","tool_name":"none"}
/api/v1/internal/tool-audit | /api/v1/internal/tool-audit | {"audit_id":"audit_none","project_id":"{own}","task_id":"{task}","execution_id":"{execution}","step_id":"work","tool_name":"none"}
/api/v1/internal/llm-usage | /api/v1/internal/llm-usage | {"usage_id":"usage_none","project_id":"{project}","task_id":"{task}","execution_id":"{execution}","step_id":"work","role":"worker","model":"none","prompt_tokens":1,"completion_tokens":1}
/api/v1/internal/llm-usage | /api/v1/internal/llm-usage | {"usage_id":"usage_none","project_id":"{own}","task_id":"{task}","execution_id":"{execution}","step_id":"work","role":"worker","model":"none","prompt_tokens":1,"completion_tokens":1}
/api/v1/internal/backlog-deposit | /api/v1/internal/backlog-deposit | {"project_id":"{project}","task_id":"{task}","kind":"bug","title":"none","detail":"none","evidence":"none","found_at":"unit"}
/api/v1/internal/backlog-deposit | /api/v1/internal/backlog-deposit | {"project_id":"{own}","task_id":"{task}","kind":"bug","title":"none","detail":"none","evidence":"none","found_at":"unit"}
/api/v1/internal/trading-orders | /api/v1/internal/trading-orders | {"id":"{order}","project_id":"{project}","idempotency_key":"none","mode":"paper","symbol":"X","action":"BUY","order_type":"MKT","qty":1,"status":"FILLED"} | says 500 for an id that is taken and writes nothing (#1400)
/api/v1/internal/trading-orders | /api/v1/internal/trading-orders | {"id":"{order}","project_id":"{own}","task_id":"{task}","idempotency_key":"none","mode":"paper","symbol":"X","action":"BUY","order_type":"MKT","qty":1,"status":"CANCELLED"} | says 500 for an id that is taken and writes nothing (#1400)
/api/v1/internal/trading-safety-events | /api/v1/internal/trading-safety-events | {"id":"{safety}","project_id":"{project}","kind":"none","detail":{}}
/api/v1/internal/trading-safety-events | /api/v1/internal/trading-safety-events | {"id":"{safety}","project_id":"{own}","kind":"none","detail":{}}
/api/v1/internal/trading-fills | /api/v1/internal/trading-fills | {"id":"fill_none","order_id":"{order}","project_id":"{project}","symbol":"X","qty":1,"price":1,"commission_usd":1}
/api/v1/internal/trading-fills | /api/v1/internal/trading-fills | {"id":"fill_none","order_id":"{order}","project_id":"{own}","symbol":"X","qty":1,"price":1,"commission_usd":1}
/api/v1/internal/trading-fills | /api/v1/internal/trading-fills | {"id":"{fill}","order_id":"{order}","project_id":"{own}","symbol":"X","qty":1,"price":1,"commission_usd":1}
/api/v1/internal/trading-fills-shadow | /api/v1/internal/trading-fills-shadow | {"id":"fill_none","order_id":"{order}","project_id":"{project}","symbol":"X","qty":1,"price":1,"commission_usd":1}
/api/v1/internal/trading-fills-shadow | /api/v1/internal/trading-fills-shadow | {"id":"fill_none","order_id":"{order}","project_id":"{own}","symbol":"X","qty":1,"price":1,"commission_usd":1}
/api/v1/internal/trading-state-replay | /api/v1/internal/trading-state-replay?project={project}
/api/v1/operator/proposals | /api/v1/operator/proposals | {"projectId":"{project}","kind":"config","blastRadius":"project","title":"none","diff":"none","rationale":"none","proposedBy":"e2e"}
/api/v1/mcp/oauth/begin | /api/v1/mcp/oauth/begin | {"project_id":"{project}","server":"none"}
/api/v1/mcp/oauth/status | /api/v1/mcp/oauth/status?project_id={project}&server=none
/api/v1/mcp/oauth/disconnect | /api/v1/mcp/oauth/disconnect | {"project_id":"{project}","server":"none"}
/api/v1/projects/from-template | /api/v1/projects/from-template | {"template":"none","projectId":"{project}"}

# The API: the pieces of its routers.
api AccountSelf identities | /api/v1/account/identities
api AccountSelf identities | /api/v1/account/identities/api_key/{key} |  | says 400 for every identity that is not the caller's own
api AccountSelf keys/claim | /api/v1/account/keys/claim | {"keyId":"{key}","secret":"sk-vornik-wrong"}
api AccountSelf link-codes | - makes a code for the caller's own account
api apiV1ProjectsHandler /amend | /api/v1/projects/{project}/tasks/{asking}/amend | {"newBrief":"changed"}
api apiV1ProjectsHandler /answer | /api/v1/projects/{project}/tasks/{asking}/messages/{question}/answer | {"content":"Red","choice":"option-1"}
api apiV1ProjectsHandler /approve | /api/v1/projects/{project}/tasks/{waiting}/approve
api apiV1ProjectsHandler /artifacts/ | /api/v1/projects/{project}/artifacts/{artifact}/extract
api apiV1ProjectsHandler /extract | - the end of the address of /artifacts/
api apiV1ProjectsHandler /cancel | /api/v1/projects/{project}/tasks/{asking}/cancel
api apiV1ProjectsHandler /close | /api/v1/projects/{project}/tasks/{asking}/close
api apiV1ProjectsHandler /diff-part | /api/v1/projects/{project}/tasks/{task}/executions/{execution}/diff-part?part=1
api apiV1ProjectsHandler /explain | /api/v1/projects/{project}/tasks/{task}/explain
api apiV1ProjectsHandler /hints | /api/v1/projects/{project}/tasks/{asking}/hints | {"content":"changed"}
api apiV1ProjectsHandler /logs | /api/v1/projects/{project}/tasks/{task}/logs
api MemoryQuarantineAction drop | /api/v1/projects/{project}/memory/quarantine/{quarantined}/drop
api apiV1ProjectsHandler /memory/rollback | /api/v1/projects/{project}/memory/rollback | {"target_epoch_id":"{epoch}","reason":"none"}
api apiV1ProjectsHandler /messages | /api/v1/projects/{project}/tasks/{asking}/messages | {"kind":"comment","content":"changed"}
api apiV1ProjectsHandler /missions | /api/v1/projects/{project}/missions | {"charter":"none"}
api apiV1ProjectsHandler /pause | /api/v1/projects/{project}/tasks/{asking}/pause
api apiV1ProjectsHandler /reject | /api/v1/projects/{project}/tasks/{waiting}/reject
api apiV1ProjectsHandler /resume | /api/v1/projects/{project}/tasks/{asking}/resume
api apiV1ProjectsHandler /retry | /api/v1/projects/{project}/tasks/{task}/retry
api apiV1ProjectsHandler /summarize | /api/v1/projects/{project}/tasks/{asking}/summarize
api apiV1ProjectsHandler /tasks | /api/v1/projects/{project}/tasks | {"taskType":"request","context":{"prompt":"none"}}
api apiV1ProjectsHandler /tasks | /api/v1/projects/{project}/tasks/{task}
api apiV1ProjectsHandler allow-push | /api/v1/projects/{project}/keys/{key}/allow-push | {"allowPush":true}
api apiV1ProjectsHandler budget | /api/v1/projects/{project}/keys/{key}/budget | {"budgetCapUsd":1}
api apiV1ProjectsHandler remove | /api/v1/projects/{project}/keys/{spare}/remove
api apiV1ProjectsHandler rotate | /api/v1/projects/{project}/keys/{key}/rotate
api apiV1ProjectsHandler workflows | /api/v1/projects/{project}/keys/{key}/workflows | {"allowedWorkflows":["{plan}"]}
api apiV1ExecutionsHandler /pause | /api/v1/executions/{paused}/pause
api apiV1ExecutionsHandler /resume | /api/v1/executions/{paused}/resume
api apiV1ExecutionsHandler /hints | /api/v1/executions/{paused}/hints | {"content":"changed"}
api apiV1ExecutionsHandler /rating | /api/v1/executions/{execution}/rating | {"verdict":"down"}
api apiV1ExecutionsHandler /retry-from-step | /api/v1/executions/{execution}/retry-from-step | {"step_id":"work"}
api apiV1ExecutionsHandler /fork-from-step | /api/v1/executions/{execution}/fork-from-step | {"step_id":"work"}
api apiV1ExecutionsHandler exchanges | /api/v1/executions/{execution}/steps/{step}/exchanges
api apiV1ExecutionsHandler input | /api/v1/executions/{execution}/steps/{step}/input
api apiV1ExecutionsHandler prompt | /api/v1/executions/{execution}/steps/{step}/prompt
api apiV1ExecutionsHandler result | /api/v1/executions/{execution}/steps/{step}/result
api Missions starters | /api/v1/projects/{project}/missions/starters
api Missions starters | /api/v1/projects/{project}/missions/{mission}
api Missions starters | /api/v1/projects/{project}/missions/{mission}/say | {"text":"changed"}
api Missions starters | /api/v1/projects/{project}/missions/{mission}/edit | {"charter":"changed"}
api Missions starters | /api/v1/projects/{project}/missions/{mission}/pause
api Missions starters | /api/v1/projects/{project}/missions/{mission}/stop
api ProjectDoctor doctor/checks/ | /api/v1/projects/{project}/doctor/checks/secrets/run
api ProjectDoctor doctor/secrets | /api/v1/projects/{project}/doctor/secrets | {"name":"{secret}","value":"another"}
api ProjectDoctor doctor | - tried as /doctor of apiV1ProjectsHandler
api ProjectDoctor /run | - the end of the address of doctor/checks/
api adminCPCRouter /cancel | /api/v1/admin/cpc/call_none/cancel
api adminHealingCandidatesItem promote | /api/v1/admin/workflow-healing/candidates/{candidate}/promote
api adminHealingCandidatesItem reject | /api/v1/admin/workflow-healing/candidates/{candidate}/reject
api adminHealingCandidatesItem run-trial | /api/v1/admin/workflow-healing/candidates/{candidate}/run-trial
api adminHealingTriggersItem /dismiss | /api/v1/admin/workflow-healing/triggers/{trigger}/dismiss
api adminHealingTriggersItem /generate-candidate | /api/v1/admin/workflow-healing/triggers/{trigger}/generate-candidate
api adminHealingTriggersItem bulk-dismiss | /api/v1/admin/workflow-healing/triggers/bulk-dismiss | {"ids":["{trigger}"]}
api AdminWorkflowProposalsItem apply | /api/v1/admin/workflow-proposals/{wfproposal}/apply
api AdminWorkflowProposalsItem decide | /api/v1/admin/workflow-proposals/{wfproposal}/decide | {"decision":"approve"}
api AdminWorkflowProposalsItem rollback | /api/v1/admin/workflow-proposals/{wfproposal}/rollback
api OperatorProposalItem /apply | /api/v1/operator/proposals/{proposal}/apply
api OperatorProposalItem /decide | /api/v1/operator/proposals/{proposal}/decide | {"decision":"approve"}
api OperatorProposalItem /rollback | /api/v1/operator/proposals/{proposal}/rollback
api OperatorJournal /resolve | - the address of /api/v1/operator/journal/
api apiV1SkillsHandler /rating-rollup | - the address of /api/v1/skills/
api SkillSetGlobal /global | /api/v1/skills/{skill}/global | {"global":true}
api instinctsRouter retire | /api/v1/instincts/{instinct}/retire
api operatorsRouter audit | /api/v1/operators/{operator}/audit
api operatorsRouter links | /api/v1/operators/{operator}/links/{speaker}
api operatorsRouter links | /api/v1/operators/{operator}/links | {"channel_speaker_id":"telegram:1"}
api projectWizardRouter /cancel | /api/v1/projects/wizard/session_none/cancel
api projectWizardRouter /commit | - the address of /api/v1/projects/wizard/
api projectWizardRouter /confirm-schedule | /api/v1/projects/wizard/session_none/confirm-schedule
api projectWizardRouter converse | - the pattern /api/v1/projects/wizard/converse
api ProjectWizardCancel /cancel | - as projectWizardRouter /cancel
api ProjectWizardCommit /commit | - as projectWizardRouter /commit
api ProjectWizardConfirmSchedule /confirm-schedule | - as projectWizardRouter /confirm-schedule
api remindersRouter /cancel | /api/v1/reminders/{reminder}/cancel
api remindersRouter /pause | /api/v1/reminders/{reminder}/pause
api remindersRouter /resume | /api/v1/reminders/{reminder}/resume
api remindersRouter from-text | /api/v1/reminders/from-text | {"text":"Tell {ownword} to water the plants","operator_id":"{operator}","channel":"webchat","channel_ref":"x","project_id":"{project}"}
api routeFeaturePath /enable | /api/v1/doctor/features/composer/enable
api routeModelProfilePath apply | - the address of /api/v1/models/profiles/
api setupSessionRouter memory/commit | /api/v1/setup/session/session_none/memory/commit
api setupSessionRouter memory/validate | /api/v1/setup/session/session_none/memory/validate
api MemoryQuarantineAction release | /api/v1/projects/{project}/memory/quarantine/{quarantined}/release

# The console: ids in the address, and its forms.
/ui/account/ | /ui/account/claim-key | key={key}
/ui/admin/ | - the pieces of adminRouter
/ui/artifacts/ | /ui/artifacts/{artifact}
/ui/assistant/draft | /ui/assistant/draft | action=draft&kind=workflow&subjectId={plan}&targetId=work&projectId={project}&currentValue=none
/ui/assistant/draft | /ui/assistant/draft | action=draft&kind=workflow&subjectId={plan}&targetId=work&projectId={own}&currentValue=none
/ui/companion/ | - sends the browser to /ui/companion
/ui/executions-bulk/cancel | /ui/executions-bulk/cancel | exec_ids={paused}
/ui/executions/ | /ui/executions/{execution}
/ui/executions/ | /ui/executions/{paused}
/ui/fixit/ | /ui/fixit/failed_task/{asking}
/ui/github/ | - the pieces of GitHubAppRouter
/ui/inbox/apply-failed/ | /ui/inbox/apply-failed/{proposal}/ack
/ui/inbox/broker-action/ | /ui/inbox/broker-action/{brokeraction}/approve
/ui/inbox/broker-actions/batch | /ui/inbox/broker-actions/batch | decision=approve&pick={brokeraction}|none
/ui/inbox/notices/ | /ui/inbox/notices/{proposal}/ack
/ui/inbox/standing/ | /ui/inbox/standing/grant_none/revoke
/ui/inbox/web-write/ | /ui/inbox/web-write/{webwrite}/approve
/ui/integrations/ | /ui/integrations/email?project={project} | project={project}
/ui/integrations/ | /ui/integrations/slack?project={project} | project={project}
/ui/integrations/ | /ui/integrations/github_app?project={project} | project={project}
device /ui/pair | - takes a pairing code and no id; wrong codes are counted for everyone together
/ui/logout | - ends the caller's own session; test/e2e/testbed signs out
/ui/memory/ | /ui/memory/{project}
/ui/missions/ | /ui/missions/{project}/{mission}
/ui/operator/accounts/ | /ui/operator/accounts/{account}
/ui/operator/regulatory/ | - the pieces of operatorRegulatoryRouter
/ui/projects/ | /ui/projects/{project}
/ui/reminders/ | /ui/reminders/{reminder}/cancel
/ui/settings/approvers/ | /ui/settings/approvers/dev_none/revoke
/ui/static/ | - files of the console, the same for everybody
/ui/static/sw.js | - a script of the console, the same for everybody
/ui/static/approve-push-sw.js | - a script of the console, the same for everybody
/ui/swarms/ | /ui/swarms/{team}
/ui/tasks-bulk/cancel | /ui/tasks-bulk/cancel | task_ids={asking}
/ui/tasks-bulk/close | /ui/tasks-bulk/close | task_ids={asking}
/ui/tasks-bulk/retry | /ui/tasks-bulk/retry | task_ids={task}
/ui/tasks/ | /ui/tasks/{task}
/ui/tasks/ | /ui/tasks/{asking}
/ui/workflows/ | /ui/workflows/{plan}

api AccountSelf identities/ | - the second address of identities
api operatorsRouter links/ | - the first address of links
api projectWizardRouter /cancel/ | - as without the slash
api projectWizardRouter /commit/ | - as without the slash
api projectWizardRouter /confirm-schedule/ | - as without the slash
api projectWizardRouter converse/ | - as without the slash
ui Dashboard /ui/ | - the home page, tried as /ui/
ui memoryRouter operators/ | - as without the slash
ui sortBaseURL /ui/ | - the start of a link
ui /reminders/ /reminders/ | - the start of the address
/.well-known/ | - public descriptions of the sign-in, the same for everybody
/api/v1/account/ | - the pieces of AccountSelf
/api/v1/playbook/ | /api/v1/playbook/TIMEOUT
/provenance/ | - answers a hash of a text whoever holds the text; no id in it
/metrics | - public by design (docs/public/security-model.md); metrics.require_admin closes it
api apiV1ExecutionsHandler /fork-from-step/ | /api/v1/executions/{execution}/fork-from-step/ | {"step_id":"work"}
api apiV1ExecutionsHandler /retry-from-step/ | /api/v1/executions/{execution}/retry-from-step/ | {"step_id":"work"}
api apiV1ProjectsHandler /messages/ | - a word inside the address of /answer
api apiV1ProjectsHandler /hints/ | /api/v1/projects/{project}/tasks/{asking}/hints/ | {"content":"none"}
api extractCheckpointID messages | - a word inside the address of /answer
api extractWebhookPath api | - a word inside the address of /api/v1/webhooks/
api extractWebhookPath v1 | - a word inside the address of /api/v1/webhooks/
api extractWebhookPath webhooks | - a word inside the address of /api/v1/webhooks/
api simpleStatusFlip approve | - the end of the address of apiV1ProjectsHandler /approve
api simpleStatusFlip pause | - the end of the address of apiV1ProjectsHandler /pause
api simpleStatusFlip reject | - the end of the address of apiV1ProjectsHandler /reject
api simpleStatusFlip resume | - the end of the address of apiV1ProjectsHandler /resume

# The console: the pieces of its routers.
ui AdminControlPlaneMCPWrite add | /ui/admin/control-plane/mcp | action=add&name=none
ui AdminControlPlaneMCPWrite remove | /ui/admin/control-plane/mcp | action=remove&name=none
ui ApproverNoticeRouter /ack | - the address of /ui/inbox/notices/
ui ApproverNoticeRouter /dismiss | /ui/inbox/apply-failed/{proposal}/dismiss
ui Approvers /remove | /ui/settings/approvers/dev_none/remove
ui Approvers /revoke | - the address of /ui/settings/approvers/
ui Approvers pair | /ui/settings/approvers/pair
ui Dashboard /ui | - the home page, tried as /ui/
ui GitHubAppRouter /github/installed | /ui/github/installed
ui GitHubAppRouter /github/manifest | /ui/github/manifest
ui githubAppRepoAction /github/repos/ | - the address of GitHubAppRouter /github/repos/
ui GitHubAppRouter /github/repos/ | /ui/github/repos/a/b/pause
ui githubAppRouterRest /github/callback | /ui/github/callback
ui githubAppRouterRest /github/forget | /ui/github/forget | confirm=yes&app_id=1
ui MemoryOperatorAction forget | /ui/memory/operators/{operator} | action=forget&key=notes&rationale=none
ui MemoryOperatorAction set | /ui/memory/operators/{operator} | action=set&key=notes&value=changed&rationale=none
ui Missions jobs | /ui/missions/{project}/{mission}/jobs/{asking}/decide
ui Missions jobs | /ui/missions/{project}/{mission}/jobs/{asking}/watch
ui Missions new | /ui/missions/new?project={project} | project={project}&charter=none
ui missionAct rules | /ui/missions/{project}/{mission}/rules | rule=none
ui missionAct rules | /ui/missions/{project}/{mission}/say | text=changed
ui missionAct rules | /ui/missions/{project}/{mission}/edit | charter=changed&confirm=1
ui missionAct rules | /ui/missions/{project}/{mission}/pause
ui missionAct rules | /ui/missions/{project}/{mission}/resume
ui missionAct rules | /ui/missions/{project}/{mission}/stop
ui missionJobAct answer | /ui/missions/{project}/{mission}/jobs/{asking}/answer | content=Red
ui missionJobAct approve | /ui/missions/{project}/{mission}/jobs/{waiting}/approve
ui missionJobAct reject | /ui/missions/{project}/{mission}/jobs/{waiting}/reject
ui missionJobAct stop | /ui/missions/{project}/{mission}/jobs/{asking}/stop
ui MyAccountAction /claim-key | /ui/account/claim-key | keyId={key}&keySecret=wrong
ui MyAccountAction /connector-repo-scope | /ui/account/connector-repo-scope | key_id={companionKey}&repo_scope=none
ui MyAccountAction /link-code | - makes a code for the caller's own account
ui MyAccountAction /oauth-revoke | /ui/account/oauth-revoke | key_id={companionKey}&client_id=none
ui MyAccountAction /unlink | /ui/account/unlink | channel=api_key&externalId={key}
ui ProjectDetail /settings | - a link inside the project's page
ui ProjectPanel drift | /ui/projects/{project}/panels/drift
ui ProjectPanel hallucination | /ui/projects/{project}/panels/hallucination
ui ProjectPanel retention-preview | /ui/projects/{project}/panels/retention-preview
ui ProjectPanel spend | /ui/projects/{project}/panels/spend
ui ProjectPanel swarm | /ui/projects/{project}/panels/swarm
ui ProjectPanel trading | /ui/projects/{project}/panels/trading
ui StandingGrantChange /ui | - the start of a link
ui TaskConversationAction /ui | - the start of a link
ui TaskConversationAction amend | /ui/tasks/{asking}/amend | content=changed
ui TaskConversationAction answer | /ui/tasks/{asking}/answer | checkpoint_id={question}&content=Red
ui TaskConversationAction approve | /ui/tasks/{waiting}/approve
ui TaskConversationAction close | /ui/tasks/{asking}/close
ui TaskConversationAction directive | /ui/tasks/{asking}/directive | content=changed
ui TaskConversationAction message | /ui/tasks/{asking}/message | content=changed
ui TaskConversationAction pause | /ui/tasks/{asking}/pause
ui TaskConversationAction reject | /ui/tasks/{waiting}/reject
ui TaskConversationAction resume | /ui/tasks/{asking}/resume
ui TaskEventsStream /events | - the address of taskRouter /events
ui adminRouter /cancel | /ui/admin/cpc/call_none/cancel
ui adminRouter /retire | /ui/admin/instincts/{instinct}/retire
ui adminRouter /models/withdraw | /ui/admin/agents/none/models/withdraw
ui adminRouter /blackbox/compare/ | /ui/admin/blackbox/compare/{task}/{asking}
ui adminRouter /blackbox/triggers/ | /ui/admin/blackbox/triggers/{trigger}/dismiss
ui adminRouter /memory/firewall/chunks/ | /ui/admin/memory/firewall/chunks/{chunk}
ui brokerActionInboxRouter /ui | - the start of a link
ui brokerActionInboxRouter approve | - the address of /ui/inbox/broker-action/
ui brokerActionInboxRouter approve-grant | /ui/inbox/broker-action/{brokeraction}/approve-grant
ui brokerActionInboxRouter reject | /ui/inbox/broker-action/{brokeraction}/reject
ui dispatchUserSessionRoute /sessions | /ui/admin/users/{account}/sessions
ui dispatchUserSessionRoute /terminate | /ui/admin/users/{account}/sessions/{session}/terminate
ui dispatchUserSessionRoute /terminate-all | /ui/admin/users/{account}/sessions/terminate-all
ui fixItDoctorRouter /actions/ | /ui/fixit/failed_task/{asking}/actions/0/apply
ui fixItDoctorRouter /actions/rollback | /ui/fixit/failed_task/{asking}/actions/rollback
ui fixItDoctorRouter /apply | - the end of the address of /actions/
ui fixItDoctorRouter /message | /ui/fixit/failed_task/{asking}/message | message=hello&session_id={fixit}
ui integrationsRouter assist | /ui/integrations/email/assist | project={project}
ui integrationsRouter probe | /ui/integrations/email/probe | project={project}
ui integrationsRouter recheck | /ui/integrations/email/recheck | project={project}
ui integrationsRouter save | /ui/integrations/email/save | project={project}
ui integrationsRouter assist | /ui/integrations/telegram/assist | project={project}
ui integrationsRouter probe | /ui/integrations/telegram/probe | project={project}
ui integrationsRouter recheck | /ui/integrations/telegram/recheck | project={project}
ui integrationsRouter save | /ui/integrations/telegram/save | project={project}
ui mcpToolsPendingAction apply | /ui/projects/{project}/mcp-tools | action=apply&server=none
ui memoryRouter entities | /ui/memory/{project}/entities
ui memoryRouter entities | /ui/memory/{project}/entities/{entity}
ui lifecyclePrincipal unknown | - the name of a caller who has none, not an address
ui memoryRouter epochs | - the start of the address of older
ui memoryRouter evict | /ui/memory/{project}/evict | chunks={chunk}&confirm=yes&reason=none
ui memoryRouter inspect | /ui/memory/{project}/inspect | content=none&execution_id={execution}
ui memoryRouter older | /ui/memory/{project}/epochs/older
ui memoryRouter operators | /ui/memory/operators
ui memoryRouter quarantine | /ui/memory/{project}/quarantine | action=drop&id={quarantined}
ui memoryRouter rollback | /ui/memory/{project}/rollback | to={epoch}&reason=none | says 500 for an epoch that is not the project's, whether it exists or not
ui memoryRouter search | /ui/memory/{project}/search?q=house
ui memoryRouter subgraph | /ui/memory/{project}/subgraph/{entity}
ui operatorAccountAction assign-key | /ui/operator/accounts/{account}/assign-key | key_id={key}
ui operatorAccountAction disable | /ui/operator/accounts/{account}/disable
ui operatorAccountAction enable | /ui/operator/accounts/{account}/enable
ui operatorAccountAction grant | /ui/operator/accounts/{account}/grant | role=viewer&projects={project}
ui operatorAccountAction link-code | /ui/operator/accounts/{account}/link-code
ui operatorAccountAction revoke-access | /ui/operator/accounts/{account}/revoke-access
ui operatorAccountAction revoke-identity | /ui/operator/accounts/{account}/revoke-identity | channel=api_key&external_id={key}
ui operatorAccountAction unassign-key | /ui/operator/accounts/{account}/unassign-key | key_id={key}
ui operatorRegulatoryRouter /report | /ui/operator/regulatory/{evaluation}/report
ui operatorRegulatoryRouter /resolve | /ui/operator/regulatory/{evaluation}/resolve
ui operatorRegulatoryRouter requests/ | /ui/operator/regulatory/requests/{evaluation}
ui projectRouter /chat/turns/ | /ui/projects/{project}/chat/turns/turn_none
ui projectRouter /documents/ | /ui/projects/{project}/documents/{document}
ui projectRouter /re-extract | /ui/projects/{project}/documents/{document}/re-extract
ui projectRouter /setup/checks/ | /ui/projects/{project}/setup/checks/secrets
ui projectRouter cancel | /ui/projects/{project}/chat/turns/turn_none/cancel
ui projectRouter new | /ui/projects/new | projectId={project}
ui projectRouter new/wizard | /ui/projects/new/wizard
ui projectRouter new/wizard/graph-preview | /ui/projects/new/wizard/graph-preview
ui renderGitHubApp https:// | - the start of a link
ui sortBaseURL /ui | - the start of a link
ui swarmRouter new | /ui/swarms/new
ui taskRouter /artifacts/ | /ui/tasks/{task}/artifacts/{artifact}/send
ui taskRouter /send | - the end of the address of /artifacts/
ui uiRefererDest /ui/ | - the start of a link
ui webWriteInboxRouter /ui | - the start of a link
ui webWriteInboxRouter approve | - the address of /ui/inbox/web-write/
ui webWriteInboxRouter reject | /ui/inbox/web-write/{webwrite}/reject
ui workflowRouter new | /ui/workflows/new
ui projectRouter /artifacts/raw | /ui/projects/{project}/artifacts/raw?path={file}
ui projectRouter /artifacts/delete | /ui/projects/{project}/artifacts/delete | path={file}
ui projectRouter /chat/messages | /ui/projects/{project}/chat/messages | prompt=hello
ui projectRouter /chat/turns | /ui/projects/{project}/chat/turns | prompt=hello
ui projectRouter /tasks/new | /ui/projects/{project}/tasks/new | prompt=hello
ui projectRouter /setup/secrets | /ui/projects/{project}/setup/secrets | name={secret}&value=another | says 400 for a name the project does not declare, whoever has it
ui lifecyclePrincipal unknown | - not an address: the name of a person the console cannot name
ui executionRouter /retry-from-step | /ui/executions/{execution}/retry-from-step | step_id=work
ui taskRouter /rate | /ui/tasks/{task}/rate | verdict=down&reason=changed

# The daemon's own mux.
/ | - every address no other pattern has; not found
/auth/ | - the sign-in itself, before there is a person
/internal/v1/node-heartbeat | /internal/v1/node-heartbeat | {"node_id":"none"}
/internal/v1/webhook-relay | /internal/v1/webhook-relay | {"project":"{project}"}
(p) | - the approver device's pages, listed by approverdevice.Routes
(mcpconnect.CallbackPath) | /auth/mcp/callback?state=none&code=none
`

func parseTable(t *testing.T) (table map[string][]door, out map[string]string) {
	t.Helper()
	table, out = map[string][]door{}, map[string]string{}
	for _, line := range strings.Split(routeTable, "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, " | ")
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
		}
		if len(f) < 2 {
			t.Errorf("not a line of the table: %s", line)
			continue
		}
		if reason, ok := strings.CutPrefix(f[1], "- "); ok {
			out[f[0]] = reason
			continue
		}
		f = append(f, "", "")
		table[f[0]] = append(table[f[0]], door{f[0], f[1], f[2], f[3]})
	}
	return table, out
}

// routesOf lists every address of the daemon, from its source.
func routesOf(t *testing.T) []door {
	t.Helper()
	table, leftOut := parseTable(t)
	used, tried := map[string]bool{}, map[string]bool{}
	var doors []door
	routes, exempt := 0, 0
	take := func(key, automatic string) {
		if used[key] {
			return
		}
		used[key] = true
		routes++
		if _, ok := leftOut[key]; ok {
			exempt++
			return
		}
		lines := table[key]
		if lines == nil && automatic != "" {
			lines = []door{{key: key, path: automatic}}
		}
		if lines == nil {
			t.Errorf("the daemon serves %q and this test does not know how to try it: add a line to routeTable, or a reason to leave it out", key)
		}
		for _, d := range lines {
			if !tried[d.path+d.body] {
				tried[d.path+d.body] = true
				doors = append(doors, d)
			}
		}
	}
	for _, source := range []struct{ dir, prefix, name string }{{"internal/api", "", "api"}, {"internal/ui", "/ui", "ui"}, {"internal/service", "", "service"}} {
		dir, prefix := source.dir, source.prefix
		patterns, pieces := testbed.Routes(t, dir)
		if len(patterns) == 0 {
			t.Fatalf("no route found in %s: the reader has gone blind", dir)
		}
		have, whole := map[string]bool{}, map[string]bool{}
		for _, p := range patterns {
			whole[strings.TrimSuffix(p, "/")] = true
		}
		for _, p := range pieces {
			have[p] = true
		}
		for _, p := range patterns {
			automatic := prefix + p
			if strings.HasSuffix(p, "/") && p != "/" {
				automatic = ""
			}
			take(prefix+p, automatic)
		}
		for _, p := range pieces {
			owner, piece, _ := strings.Cut(p, " ")
			if bases[owner] == "" && whole[strings.TrimSuffix(piece, "/")] {
				continue // the start of a pattern, not a piece of one
			}
			automatic := ""
			if base := bases[owner]; base != "" && strings.HasPrefix(piece, "/") &&
				(!strings.HasSuffix(piece, "/") || have[strings.TrimSuffix(p, "/")]) { // the same with and without the slash
				automatic = base + piece
			}
			take(source.name+" "+p, automatic)
		}
	}
	for _, r := range approverdevice.Routes() {
		take("device "+r.Path, r.Path)
	}
	for key := range table {
		if !used[key] {
			t.Errorf("routeTable has %q, which the daemon no longer serves: remove it", key)
		}
	}
	for key := range leftOut {
		if !used[key] {
			t.Errorf("routeTable leaves out %q, which the daemon no longer serves: remove it", key)
		}
	}
	sort.Slice(doors, func(i, j int) bool { return doors[i].path+doors[i].body < doors[j].path+doors[j].body })
	t.Logf("%d routes in the source: %d left out with a reason, the others tried at %d addresses", routes, exempt, len(doors))
	return doors
}
