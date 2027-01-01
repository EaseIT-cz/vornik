package service

import (
	"bytes"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1377: the daemon's alert reads the stored switch of the mission. This
// daemon has no Telegram bot, so an alert that would go out ends at the channel.
func TestMissionSwitches1377_TheAlertReadsTheStoredSwitch(t *testing.T) {
	repo := sqlite.NewMissionRepository(sqlitetest.Memory(t).DB)
	var log bytes.Buffer
	c := &Container{Logger: zerolog.New(&log), repos: &storage.Repositories{Missions: repo}, Config: &config.Config{
		SteeringNotificationsEnabled: true,
		SteeringOperatorAlert:        config.SteeringOperatorAlertConfig{Channel: "telegram", Session: "555"},
	}}
	for id, wants := range map[string]string{"msn_on": "configured channel has no outbound", "msn_off": "the mission's messages are switched off"} {
		require.NoError(t, repo.Create(t.Context(), &persistence.Mission{ID: id, ProjectID: "p1", Charter: "x", Status: persistence.MissionActive,
			DailyTokenLimit: 1, NotifyNeeds: id == "msn_on", CreatedBy: "user:u1", CreatedAt: time.Now()}))
		log.Reset()
		c.operatorAlertNotifier().NotifySteeringRequired(t.Context(), &persistence.Task{ID: "task_" + id, ProjectID: "p1", MissionID: &id,
			CreationSource: persistence.TaskCreationSourceAutonomous}, string(persistence.TaskStatusAwaitingInput))
		require.Contains(t, log.String(), wants, id)
	}
}
