package datasubject

import (
	"context"
	"fmt"
)

// The name on a person's account (GitHub #1346; GDPR design, amendment
// 2026-12-25). An erasure removes the person's sign-ins. The account row stays,
// because tasks, groups and audit rows name it by id, so its name is replaced
// once no sign-in is left.

// ErasedAccountName replaces users.display_name.
const ErasedAccountName = "Erased account"

// AccountNameOutcome is what an erasure did with the name on one account.
type AccountNameOutcome struct {
	AccountID string `json:"account_id"`
	// Replaced is false when the name was kept, because SignInsLeft sign-ins
	// still use the account.
	Replaced    bool `json:"replaced"`
	SignInsLeft int  `json:"sign_ins_left"`
}

// AccountAnonymiser replaces the name on an account no sign-in is left for.
type AccountAnonymiser interface {
	AnonymiseAccount(ctx context.Context, accountID string) (AccountNameOutcome, error)
}

// The subject-facing sentences for the account's name.
const (
	NarrativeAccountNameReplaced = "The name on this account was replaced by a neutral text. The account " +
		"itself was kept without a name, because records of past work refer to its number."
	NarrativeAccountNameKept = "The name on this account was kept, because the account still has a way to " +
		"sign in that was not part of this erasure. Its sessions, link codes and groups were kept with it."
)

// explainAccountNames gives every account action its reason: whether the name
// will go, judged by the sign-ins this plan does not delete. This is what the
// operator reads before confirming; the store decides again when it runs.
func explainAccountNames(plan *ErasurePlan, items []Item) {
	deleted := map[string]bool{}
	for _, a := range plan.Actions {
		if a.Table == TableUserIdentities && a.Disposition == DispositionDelete {
			deleted[a.RowID] = true
		}
	}
	for i, it := range items {
		if it.Table != TableUsers {
			continue
		}
		left := 0
		for _, id := range it.SignIns {
			if !deleted[id] {
				left++
			}
		}
		plan.Actions[i].Reason = "no sign-in is left after this erasure, so the account's name is replaced; the account is kept"
		if left > 0 {
			plan.Actions[i].Reason = fmt.Sprintf("the account's name is KEPT: %d sign-in(s) of this account are not part "+
				"of this erasure. If they are this person's too, link them first (user_identities)", left)
		}
	}
}

// applyAnonymise replaces an account's name and records the outcome. The store
// that deletes rows does it; an executor whose store cannot is a fault, so the
// request stays open.
func (e *Executor) applyAnonymise(ctx context.Context, a Action, res *ErasureResult) {
	fail := func(msg string) {
		res.Failed = append(res.Failed, FailedAction{Table: a.Table, RowID: a.RowID, Err: msg})
	}
	store, ok := e.Rows.(AccountAnonymiser)
	if !ok {
		fail("this executor's store cannot replace the name on an account")
		return
	}
	out, err := store.AnonymiseAccount(ctx, a.RowID)
	if err != nil {
		fail(err.Error())
		return
	}
	res.AccountNames = append(res.AccountNames, out)
}

// keptAccountNames counts the accounts whose name stayed.
func (r *ErasureResult) keptAccountNames() int {
	n := 0
	for _, a := range r.AccountNames {
		if !a.Replaced {
			n++
		}
	}
	return n
}

func (r *ErasureResult) accountNameEntries() []NarrativeEntry {
	var out []NarrativeEntry
	for _, a := range r.AccountNames {
		outcome := NarrativeAccountNameKept
		if a.Replaced {
			outcome = NarrativeAccountNameReplaced
		}
		out = append(out, NarrativeEntry{Table: TableUsers, RowID: a.AccountID,
			What: "the name on your account", Outcome: outcome})
	}
	return out
}

// NameColumnReasons lists the columns that by their name could hold a person's
// name and that no access report reads, each with the reason
// (TestEveryPersonNameColumnIsDecided). Key: "table.column".
//
// Two kinds of reason live here: "not a person" names something else, and "can
// name a person" is a real gap, stated so that nobody reads the list as clean.
var NameColumnReasons = map[string]string{
	"agent_secrets.name":                    "not a person: the name of a stored secret",
	"companion_oauth_clients.client_name":   "not a person: the application's name, as it registered itself",
	"data_subject_links.table_name":         "not a person: a table",
	"extracted_documents.extractor_name":    "not a person: the program that read the document",
	"forge_ci_outcomes.workflow_name":       "not a person: a CI workflow",
	"groups.name":                           "not a person: an access group",
	"instance_milestones.name":              "not a person: a milestone of the installation",
	"intent_verdicts.tool_name":             "not a person: a tool",
	"migrations.name":                       "not a person: a schema change",
	"sqlite_sequence.name":                  "not a person: a table, in SQLite's own bookkeeping",
	"vornik_data_migrations.name":           "not a person: a data change",
	"mcp_oauth_tokens.server_name":          "not a person: a connected server",
	"project_skill_versions.name":           "not a person: a skill",
	"project_skills.name":                   "not a person: a skill",
	"tool_audit_log.tool_name":              "not a person: a tool",
	"workflow_healing_triggers.metric_name": "not a person: a metric",

	"data_subjects.display_name": "the subject index itself: kept with the request ledger, see UncoveredTable",

	"api_keys.name": "can name a person: the label someone typed for a key. An erasure replaces it for the person's " +
		"keys (GitHub #1397); the access report names the key by its id",
	"project_skills.author": "can name a person: the author the submitting client stated. Not linked to a subject; an erasure masks the person there (GitHub #1430)",
	"mission_chat_replies.author": "not a name: the account id of the administrator who wrote to a mission. An erasure of " +
		"that person deletes the row",
	"telegram_task_threads.topic_name": "can name a person: the title of a task's thread. An erasure masks the " +
		"person in it when they started the task; it goes with its task",
	"project_memory_chunks.source_name": "can name a person: a file or source name. Not in the access report; an " +
		"erasure of the record removes it with the row",
	"memory_ingest_audit.source_name": "can name a person: a file or source name in an audit record, see UncoveredTable",
	"memory_eviction_audit.source_name": "can name a person: a file or source name in an audit record, see " +
		"UncoveredTable",
}
