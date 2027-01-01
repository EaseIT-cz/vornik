package api

// The config_template_drift pointer (drift design, "The check only pays off
// through the messages of checks that already fire"; round 5 F2).
//
// Issue #61(a)'s reporter was not missing a check: workflow_onfail_masking
// fired correctly, and nothing told them their deployed workflow predated the
// marker it honours. So a row whose findings name the content of a deployed
// config file carries a pointer to config_template_drift — appended by ONE
// post-processing step after every check has run, so no check can forget it,
// and only while config_template_drift is WARNING: never when it is SKIPPED
// (it would point at a check that did not run — the CE default until the
// package routes run the installer) and never when it is OK.

// templateDriftPointer is the sentence appended to a registry row.
const templateDriftPointer = " — config_template_drift reports deployed configs that differ from what this version ships; " +
	"if this finding is about one of them, the fix may already be in the template (see that row)."

// doctorCheckConfigPointer classifies EVERY check method RunDoctor calls: the
// check name when its findings name content of a deployed config file (tunable
// or canonical — the rows that get the pointer), "" when they do not. A test
// parses RunDoctor and fails when a called check is missing here, so adding a
// check forces the decision rather than defaulting it.
var doctorCheckConfigPointer = map[string]string{
	// Findings about deployed config content — the registry.
	"checkWorkflowOnFailMasking": "workflow_onfail_masking",
	"checkWorkflowMDShape":       "workflow_md_shape",
	"checkRolePromptSanity":      "role_prompt_sanity",
	"checkWorkflowSwarmCompat":   "workflow_swarm_compat",
	"checkDispatcherRole":        "dispatcher_role",
	"checkRoleLibrary":           "role_library",
	"checkRoleOutputCap":         "role_output_cap",      // names a role's model, reasoning level and maxTokens (#1074)
	"checkRoleThinkingCap":       "role_thinking_cap",    // names a role's reasoning, reasoningBudgetTokens and maxTokens (#1259)
	"checkMCPRoleUnreachable":    "mcp_role_unreachable", // names projects and their swarms' role tools (#1216)
	"checkProjectToolList":       "project_tool_list",    // names projects' and roles' tool lists (#1275)
	"checkForgeFeatures":         "forge_features",       // names projects' forge keys (#1138)

	// Do not report on the content of a deployed config file (runtime state,
	// the database, images, secrets, the host, or config.yaml itself).
	"checkConfigTemplateDrift":      "",
	"checkScraperToken":             "", // a running service and config.yaml's entry (#1711)
	"checkScraperUnregistered":      "", // config.yaml's mcp.servers and a running service (#1216)
	"checkAgentImages":              "",
	"checkAgentImageUID":            "",
	"checkAgentImageRelease":        "", // the installed image and the release, no config content (#1291)
	"checkProjectFoldersShared":     "", // the cluster's nodes and config.yaml (#1543)
	"checkAgentLLMAPIKey":           "",
	"checkAgentLLMTopology":         "",
	"checkAgentDaemonReach":         "",
	"checkAgentModelCircuits":       "",
	"checkAPIKeyStrength":           "",
	"checkAPISecurityPosture":       "",
	"checkDBCredentialStrength":     "", // config.yaml / env secrets (#412)
	"checkDBListenExposure":         "", // host sockets (#412)
	"checkDBPoolHeadroom":           "", // server connection limits, not config content (#1042)
	"checkCredentialReuse":          "", // config.yaml / env secrets (#412)
	"checkAutonomyBudgetGuard":      "",
	"checkBreachDeadlines":          "",
	"checkBudgetUtilisation":        "",
	"checkBuildProvenance":          "",
	"checkConfigClassCompat":        "",
	"checkConfigCRLF":               "",
	"checkConfigSecretHygiene":      "",
	"checkConfigValidation":         "",
	"checkConnectorAuth":            "",
	"checkMCPOAuthTokensSealed":     "",
	"checkToolCredentialNames":      "", // config.yaml's secrets.tool_credentials (#1383)
	"checkCostAttribution":          "",
	"checkDatabaseSchema":           "",
	"checkPostgresCollation":        "", // #1194: names databases and versions, no config content
	"checkEnvFileFreshness":         "",
	"checkEvalSuiteLint":            "",
	"checkFallbackRungs":            "",
	"checkGatewayHealthy":           "",
	"checkGitConfigComposition":     "",
	"checkImageFreshness":           "",
	"checkLegacyImageNames":         "",
	"checkLeaderLocksHealth":        "",
	"checkVerificationSources":      "", // #1062: measures stored verdicts, names no config
	"checkModelCallsLive":           "",
	"checkHealingJudgeFamily":       "",
	"checkWriteJudge":               "",
	"checkIndependentCheckers":      "",
	"checkModelCircuits":            "",
	"checkModelHealth":              "",
	"checkModelRouteCoverage":       "",
	"checkChatModelFallback":        "",
	"checkOrphanedWatchers":         "",
	"checkOrphanFKRows":             "",
	"checkOrphanWorktrees":          "",
	"checkPreservedWork":            "",
	"checkPodmanConfig":             "",
	"checkPricingCoverage":          "",
	"checkPricingDrift":             "",
	"checkProjectConfigSkew":        "",
	"checkProjectDependencies":      "",
	"checkRetentionEnabled":         "",
	"checkSyntheticVoiceReplies":    "",
	"checkSchemaGateDrift":          "",
	"checkScraperProfileFreshness":  "",
	"checkSecretsPermissions":       "",
	"checkSlackSlashCommand":        "",
	"checkProjectChannels":          "",
	"checkEmailStrictAuth":          "", // #1647: names projects whose strict auth lacks trusted_auth_servers
	"checkStaleLeases":              "",
	"checkStuckExecutions":          "",
	"checkSubjectRequestDeadlines":  "",
	"checkAIOutputMarking":          "",
	"checkTaskStateAudit":           "",
	"checkToolAuditRedaction":       "",
	"checkRedactionSeams":           "",
	"checkUnclassifiedShare":        "",
	"checkUndeclaredConfigKeys":     "",
	"checkStartHeld":                "",
	"checkMemoryTextDamage":         "",
	"checkWebWritesInsecure":        "",
	"checkSecretStoreKey":           "",
	"checkCredentialsInEnvFiles":    "",
	"checkApproverDevices":          "",
	"checkAgentNamespaceBudget":     "",
	"checkAgentRefusalBurst":        "",
	"checkA2ACorpusWalk":            "",
	"checkRemindersUndelivered":     "",
	"checkChatSendersWithoutAccess": "", // counts of people, never config content
	"checkRestoreReload":            "",
	"checkMemorySensitivityCap":     "",
	"checkAgentChangeStaysApplied":  "",
	"checkAgentModelCatalogue":      "", // config.yaml (agent_admin.models), not a deployed config file
	"checkProvenanceClone":          "", // project memory.provenance_clone; a daemon-only clone, not a deployed config file
	"checkStuckBrokerActions":       "",
	"checkCompanionSubscriptions":   "", // GitHub #1115: subscription rows, never config content
	"checkCompanionPushAbandoned":   "", // GitHub #1149: push rows and a target's host, never config content
	"checkPushCredentialNotSent":    "", // GitHub #1759: approved push targets' hosts, never a deployed config file
	"checkBrokerAuditChannel":       "", // a running broker's /health, not deployed config content
	"checkMCPProjectConnections":    "",
	"checkMCPCallFailures":          "", // #1010: call outcomes, not deployed config
	"checkModelTemplateRefusals":    "", // #1014: refusals seen since start, not deployed config
	"checkAgentReadRejudge":         "",
	"checkAgentCGNATConnections":    "", // approved agent connections' resolved addresses, not a deployed config file
	"checkAgentPrivateHostsUnused":  "", // agent_admin.private_api_hosts against approved agent connections, not a deployed config file
	"checkWorkspaceCanonical":       "",
}

// appendTemplateDriftPointer adds the pointer to every non-OK registry row,
// when and only when config_template_drift is WARNING in the same report.
func appendTemplateDriftPointer(checks []DoctorCheck) {
	drifting := false
	for _, c := range checks {
		if c.Name == "config_template_drift" && c.Status == "WARNING" {
			drifting = true
		}
	}
	if !drifting {
		return
	}
	registry := map[string]bool{}
	for _, name := range doctorCheckConfigPointer {
		if name != "" {
			registry[name] = true
		}
	}
	for i := range checks {
		c := &checks[i]
		if registry[c.Name] && c.Status != "OK" && c.Status != "SKIPPED" {
			c.Message += templateDriftPointer
		}
	}
}
