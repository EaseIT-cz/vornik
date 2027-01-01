package ui

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1337: Home said only how many missions wait, not what the others do.
func TestHomeMissions1337(t *testing.T) {
	g := newMissionRig(t)
	block := regexp.MustCompile(`(?s)data-block="missions".*?</section>`)
	assert.Empty(t, block.FindString(g.get("/")), "no mission, no heading")

	works := g.mission("garden", "Water the garden.", nil)
	g.task(works, "Fill the can", persistence.TaskStatusRunning, nil)
	asks := g.mission("garden", "Buy <b>seeds</b>.", nil)
	g.asks(asks, "Which ones?")
	g.mission("garden", "Old plan.", func(m *persistence.Mission) { m.Status = persistence.MissionStopped })
	list := block.FindString(g.get("/"))
	assert.Contains(t, list, `href="/ui`+missionPath(works)+`"`)
	assert.Contains(t, list, "1 job in flight")
	assert.Contains(t, list, "Buy &lt;b&gt;seeds&lt;/b&gt;.")
	assert.NotContains(t, list, "Old plan.")
	assert.Less(t, strings.Index(list, "seeds"), strings.Index(list, "Water the garden"), "those that wait come first")

	for i := range homeMissionsShown {
		g.mission("garden", fmt.Sprintf("Plan %d.", i), nil)
	}
	assert.Contains(t, block.FindString(g.get("/")), "(2 more)")
	assert.Empty(t, block.FindString(g.do(http.MethodGet, "/", &member754, nil, "same-origin").Body.String()), "only for those who may see missions")
}
