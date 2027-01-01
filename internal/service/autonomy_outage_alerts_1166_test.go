package service

import (
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
)

// GitHub #1166: the outage alert reaches an operator only if the daemon hands
// the operator channel to the autonomy manager.
func TestAutonomy1166_OutageAlertsFollowTheOperatorChannel(t *testing.T) {
	c := container894(t, "all")
	if c.autonomyManager.OutageAlertsWired() {
		t.Fatal("no steering_operator_alert is configured, yet outage alerts report as wired")
	}
	c.Logger = zerolog.Nop()
	c.autonomyManager.Stop()
	c.Config.SteeringNotificationsEnabled = true
	c.Config.SteeringOperatorAlert = config.SteeringOperatorAlertConfig{Channel: "telegram", Session: "555"}
	c.initAutonomy()
	if !c.autonomyManager.OutageAlertsWired() {
		t.Fatal("steering_operator_alert is configured, but the autonomy manager has no outage alerter")
	}
}
