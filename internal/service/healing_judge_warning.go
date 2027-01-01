package service

import (
	"context"
	"time"

	"vornik.io/vornik/internal/configassist"
)

// checkConfigAssistant runs at the start and after each reload, on the
// configuration in force (GitHub #1486): it warns of a judge that cannot judge,
// and records the consultation switch in the audit log.
func (c *Container) checkConfigAssistant() {
	if c.configAssist == nil {
		return
	}
	if msg := healingJudgeWarning(c.configAssist.JudgePairProblem()); msg != "" {
		c.Logger.Warn().Msg(msg)
	}
	// Bounded: a store that hangs must not hold a reload.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	consult := c.liveConfig().ConfigAssistant.Consult
	if err := configassist.ReconcileConsultToggle(ctx, c.configAssist.Audit, consult.Enabled, consult.Peer); err != nil {
		c.Logger.Warn().Err(err).Msg("config-assistant: the consultation switch could not be recorded in the audit log")
	}
}

// healingJudgeWarning is the log line for a healing producer whose judge
// cannot judge it (GitHub #891, config-assistant design §7.3a), or "" when
// problem is "". The doctor row healing_judge_family says the same.
func healingJudgeWarning(problem string) string {
	if problem == "" {
		return ""
	}
	return "workflow healing: every config-assistant candidate will be refused (JUDGE_SAME_FAMILY): " + problem +
		"; deterministic recipe candidates still run. Set config_assistant.judge_model to a model of a different family (vornikctl doctor: healing_judge_family)"
}
