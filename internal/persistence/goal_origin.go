package persistence

// Goal origin: the creation SURFACE that wrote a task's goal, recorded on
// tasks.goal_origin when the row is created and never changed afterwards
// (knowledge-skill learning-loop design, amendment 2026-10-13; GitHub #347).
//
// It records a fact, not a verdict: which surface wrote the words. The
// verdict lives in GoalOriginIsFirstParty, so a policy change needs no
// backfill. Every task-creation site stamps one of these constants; a row
// with no value (every row written before migration 230, or a site that
// forgot) is treated as unknown, and the skill distiller refuses it.
//
// The value must only ever be a constant chosen by the creating code. It is
// never copied from a request field, a payload or a model's output, and no
// UPDATE statement names the column (goal_origin_sites_test.go enforces the
// first; repotest enforces the second).
const (
	// First-party: the words came from the key holder, the signed-in
	// operator, project config or the daemon itself.
	TaskGoalOriginREST      = "rest"      // POST /api/v1/projects/{id}/tasks
	TaskGoalOriginCompanion = "companion" // companion MCP delegate
	TaskGoalOriginUI        = "ui"        // the web UI's create-task form
	TaskGoalOriginAutonomy  = "autonomy"  // the autonomy manager's tick
	TaskGoalOriginDoctor    = "doctor"    // the project doctor's smoke run

	// The same two surfaces when the caller was of the operator class: one who
	// may approve a held write (GitHub #1406). Only TypedGoalOrigin stamps them.
	TaskGoalOriginRESTOperator = "rest_operator"
	TaskGoalOriginUIOperator   = "ui_operator"

	// Third-party: the words came from someone the daemon does not
	// authenticate as the operator, or from a model that may have read
	// anything.
	TaskGoalOriginBroker   = "broker"    // broker delegate / schedule fire / workflow preview (its scratch database only)
	TaskGoalOriginReminder = "reminder"  // a scheduled reminder firing
	TaskGoalOriginWebhook  = "webhook"   // an inbound signed webhook
	TaskGoalOriginGitHub   = "github"    // the GitHub channel (issues, PRs)
	TaskGoalOriginGitHubCI = "github_ci" // a GitHub CI outcome
	TaskGoalOriginChat     = "chat"      // the chat dispatcher (Telegram, Slack, email, web chat, voice)
	TaskGoalOriginA2A      = "a2a"       // an A2A caller
	TaskGoalOriginMission  = "mission"   // a mission's turn: its model wrote the goal (GitHub #1230)

	// Derived: the goal was written by a parent's model or copied from
	// another task. Judged at the lineage root; a derived row that becomes a
	// root (OrphanChildren) is not first-party.
	TaskGoalOriginCheckpoint     = "checkpoint"
	TaskGoalOriginRoute          = "route"
	TaskGoalOriginDelegation     = "delegation"
	TaskGoalOriginSpawnProject   = "spawn_project"
	TaskGoalOriginCallProject    = "call_project"
	TaskGoalOriginFork           = "fork"
	TaskGoalOriginCounterfactual = "counterfactual"
)

var knownGoalOrigins = map[string]bool{
	TaskGoalOriginREST:           true,
	TaskGoalOriginCompanion:      true,
	TaskGoalOriginUI:             true,
	TaskGoalOriginRESTOperator:   true,
	TaskGoalOriginUIOperator:     true,
	TaskGoalOriginAutonomy:       true,
	TaskGoalOriginDoctor:         true,
	TaskGoalOriginBroker:         true,
	TaskGoalOriginReminder:       true,
	TaskGoalOriginWebhook:        true,
	TaskGoalOriginGitHub:         true,
	TaskGoalOriginGitHubCI:       true,
	TaskGoalOriginChat:           true,
	TaskGoalOriginA2A:            true,
	TaskGoalOriginMission:        true,
	TaskGoalOriginCheckpoint:     true,
	TaskGoalOriginRoute:          true,
	TaskGoalOriginDelegation:     true,
	TaskGoalOriginSpawnProject:   true,
	TaskGoalOriginCallProject:    true,
	TaskGoalOriginFork:           true,
	TaskGoalOriginCounterfactual: true,
}

// IsReplayGoalOrigin reports a task that runs another task again. It only reads:
// who may create such a task is a law (counterfactual_trust_1073_law_test.go).
func IsReplayGoalOrigin(origin string) bool {
	return origin == TaskGoalOriginFork || origin == TaskGoalOriginCounterfactual
}

// IsKnownGoalOrigin reports whether origin is one of the constants above.
// Empty (NULL) and any other string are unknown.
func IsKnownGoalOrigin(origin string) bool { return knownGoalOrigins[origin] }

// TypedGoalOrigin is the origin of a goal somebody sent to surface (rest or ui).
// operator says whether that caller is of the operator class, as the approval of
// a held write asks it (api.IsAdminClassRequest).
func TypedGoalOrigin(surface string, operator bool) string {
	switch {
	case operator && surface == TaskGoalOriginREST:
		return TaskGoalOriginRESTOperator
	case operator && surface == TaskGoalOriginUI:
		return TaskGoalOriginUIOperator
	}
	return surface
}

// GoalOriginSurface is the surface of an origin, whoever used it: for a reader
// that does not ask for the operator class.
func GoalOriginSurface(origin string) string {
	switch origin {
	case TaskGoalOriginRESTOperator:
		return TaskGoalOriginREST
	case TaskGoalOriginUIOperator:
		return TaskGoalOriginUI
	}
	return origin
}

// GoalOriginIsOperators reports that the goal is the operator's own words and may
// justify a held write (GitHub #1406). A plain rest or ui is not enough: a
// project's key and a project's member write there too, and so did every task from
// before this mark.
func GoalOriginIsOperators(origin string) bool {
	return origin == TaskGoalOriginRESTOperator || origin == TaskGoalOriginUIOperator
}

// GoalOriginIsFirstParty is the closed allowlist of surfaces whose goal text
// is the operator's own. Everything else, unknown values included, is not.
func GoalOriginIsFirstParty(origin string) bool {
	switch GoalOriginSurface(origin) {
	case TaskGoalOriginREST, TaskGoalOriginCompanion, TaskGoalOriginUI,
		TaskGoalOriginAutonomy, TaskGoalOriginDoctor:
		return true
	}
	return false
}

// NotReplayRowSQL is NotReplayTaskSQL for a query that reads tasks itself: true
// for a tasks row that is no counterfactual replay.
const NotReplayRowSQL = "COALESCE(goal_origin, '') <> '" + TaskGoalOriginCounterfactual + "'"

// NotReplayTaskSQL returns a SQL condition that is true unless taskIDColumn
// names a counterfactual replay task (GitHub #1077, autonomy black box
// design, amendment 2026-12-11): a replay teaches nothing. Pass a qualified
// column ("execution_step_outcomes.task_id", "a.task_id"), so the subquery
// cannot bind it to its own table. NOT EXISTS keeps a row whose task id is
// empty or NULL, or whose task was deleted; NOT IN would drop the NULLs.
// The same text runs on both drivers.
func NotReplayTaskSQL(taskIDColumn string) string {
	return "NOT EXISTS (SELECT 1 FROM tasks rt WHERE rt.id = " + taskIDColumn +
		" AND rt.goal_origin = '" + TaskGoalOriginCounterfactual + "')"
}
