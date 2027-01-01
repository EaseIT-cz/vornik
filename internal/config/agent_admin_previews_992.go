package config

import (
	"fmt"
	"time"
)

// The limits of a workflow preview (agent-administered design part 09,
// correction 2026-12-25, GitHub #992).

// PreviewDeadline is how long a preview may run. Not configurable: the record
// of previews takes a longer-running one for dead (WorkflowPreviewStale).
const PreviewDeadline = 10 * time.Minute

const maxPreviewUSD = 5

// PreviewsOn reports whether Preview is offered; on unless set false.
func (a AgentAdminConfig) PreviewsOn() bool {
	return a.PreviewsEnabled == nil || *a.PreviewsEnabled
}

// EffectivePreviewUSD returns the configured or default cap.
func (a AgentAdminConfig) EffectivePreviewUSD() float64 {
	if a.PreviewUSD > 0 {
		return a.PreviewUSD
	}
	return 0.50
}

// EffectivePreviewsPerDay returns the configured or default count.
func (a AgentAdminConfig) EffectivePreviewsPerDay() int {
	if a.PreviewsPerDay > 0 {
		return a.PreviewsPerDay
	}
	return 5
}

func (a AgentAdminConfig) validatePreviews() error {
	if a.PreviewUSD < 0 || a.PreviewUSD > maxPreviewUSD {
		return fmt.Errorf("agent_admin.preview_usd must be from 0 (the default, 0.50) to %d", maxPreviewUSD)
	}
	if a.PreviewsPerDay < 0 {
		return fmt.Errorf("agent_admin.previews_per_day must not be negative; previews_enabled: false turns previews off")
	}
	return nil
}
