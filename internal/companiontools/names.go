// Package companiontools names the companion endpoint's tools, so config
// and the grant can check a key's tool list without importing internal/api
// (GitHub #1112; LLD 26 §6). TestCompanionTools1112_NamesMatchTheToolDefinitions
// pins this list to the endpoint's own definitions.
package companiontools

import (
	"fmt"
	"slices"
)

// Names is every companion tool, in the endpoint's order.
var Names = []string{
	"call_ticket", // GitHub #1227
	"delegate",
	"status",
	"task_logs",
	"result",
	"cancel",
	"reply",
	"subscribe",
	"unsubscribe",
	"propose_schedule",
	"list_schedules",
	"remove_schedule",
	"list",
	"catalog",
	"whoami",
	"report_problem",
	"recall",
	"remember",
	"recent_memory",
	"memory_list",
	"list_scopes",
	"memory_correct",
	"skill_propose",
	"skill_search",
	"skill_get",
	"skill_list",
	"skill_approve",
	"skill_reject",
	"skill_set_global",
	"task_explain",
	"daemon_log",
	"doctor",
	"list_artifacts",
	"read_artifact",
}

// ValidateList checks a tool allowlist: present but empty, or naming a tool
// that does not exist, is refused. nil (no list) is valid.
func ValidateList(tools []string) error {
	if tools == nil {
		return nil
	}
	if len(tools) == 0 {
		return fmt.Errorf("the tool list is empty; omit it to offer every tool the key may call")
	}
	for _, t := range tools {
		if !slices.Contains(Names, t) {
			return fmt.Errorf("%q is not a companion tool", t)
		}
	}
	return nil
}
