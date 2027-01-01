package api

import "fmt"

// supportReportOmits names the checks the support report leaves out (GitHub
// #1273). A bundle can be attached to a public issue, so some must stay out:
// they name weak keys, exposed listeners or unredacted stores. The others were
// never added; one that would help a reader can move to RunReportReadOnly.
// TestSupportReport1273_NamesWhatItLeavesOut fails when a check is in neither.
var supportReportOmits = []string{
	"agent_llm_api_key", "api_key_strength", "autonomy_budget_guard", "build_provenance",
	"config_secret_hygiene", "cost_attribution_source_mix", "credential_reuse",
	"db_credential_strength", "db_listen_exposure", "db_pool_headroom", "dispatcher_role",
	"env_file_freshness", "eval_suite_lint", "mcp_role_unreachable", "model_tiers",
	"orphan_fk_rows", "orphan_worktrees", "preserved_work", "pricing_coverage",
	"pricing_drift", "push_credential_not_sent", "redaction_seams", "role_library", "role_output_cap",
	"role_prompt_sanity", "role_thinking_cap", "scraper_registered", "scraper_token",
	"secrets_permissions", "tool_audit_redaction", "workflow_md_shape", "workflow_onfail_masking",
	"workspace_canonical_layout",
}

// supportReportScope says so in the report itself, so a reader does not take
// a short list for a clean one.
func supportReportScope() DoctorCheck {
	return DoctorCheck{
		Name:    "support_report_scope",
		Status:  "SKIPPED",
		Message: fmt.Sprintf("%d checks are not in this report; `vornikctl doctor` runs them", len(supportReportOmits)),
		Items:   append([]string(nil), supportReportOmits...),
	}
}
