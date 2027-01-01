package api

// GitHub #1192, companion operator skills design §12: configure-vornik walks
// the user through the model each part of Vornik uses.

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
)

func configureSkill1192(t *testing.T) string {
	t.Helper()
	for _, sk := range pluginSkills() {
		if sk.Name == "configure-vornik" {
			return sk.Text
		}
	}
	t.Fatal("no configure-vornik skill")
	return ""
}

// The slot table is a list, and a list goes stale in silence. So every model
// setting memory has must be a row, and every model setting a row names must
// exist: a new memory step without a row fails here.
func TestConfigureSkill1192_EveryMemoryModelIsASlot(t *testing.T) {
	want := map[string]bool{}
	config.WalkKeys(reflect.ValueOf(config.Config{}), true, func(key string, _ reflect.StructField, _ reflect.Value) {
		if strings.HasPrefix(key, "memory.") && strings.HasSuffix(key, "model") {
			want[key] = true
		}
	})
	require.GreaterOrEqual(t, len(want), 9, "the walk found too few memory model settings to prove anything: %v", want)

	got := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| [^|]+ \\| `(memory\\.[a-z_.]+)` \\|").FindAllStringSubmatch(configureSkill1192(t), -1) {
		got[m[1]] = true
	}
	assert.Equal(t, want, got, "the slot table and the memory model settings differ")
}

// The skill states what an unset knowledge-graph model runs on, because no
// command prints it. This holds the statement to the daemon's own fallback.
func TestConfigureSkill1192_GraphDefaultsAreTheDaemons(t *testing.T) {
	src, err := os.ReadFile("../service/container_autonomy.go")
	require.NoError(t, err)
	skill := configureSkill1192(t)
	for _, stage := range []string{"extractor", "resolver", "relationship", "validator"} {
		m := regexp.MustCompile(stage + `Model = "([^"]+)"`).FindSubmatch(src)
		require.NotNil(t, m, "no built-in default for the %s stage", stage)
		assert.Regexp(t, "`memory\\.graph\\."+stage+"_model` \\| `"+regexp.QuoteMeta(string(m[1]))+"` \\|", skill)
	}
}

// The probe the skill prints is a request the chat endpoint accepts, with one
// tool offered.
func TestConfigureSkill1192_ProbeBodyDecodes(t *testing.T) {
	m := regexp.MustCompile(`(?s)/chat/completions".*?-d '(\{.*?\})'\n`).FindStringSubmatch(configureSkill1192(t))
	require.NotNil(t, m, "the skill prints no probe call")
	var req chat.ChatRequest
	require.NoError(t, json.Unmarshal([]byte(m[1]), &req))
	assert.Equal(t, "MODEL-ID", req.Model)
	assert.Len(t, req.Messages, 1)
	require.Len(t, req.Tools, 1)
	assert.Equal(t, "get_time", req.Tools[0].Function.Name)
}

// What must be said before a switch, in every client's copy: the text leaves
// for a remote provider, the memory width, and the restart a reload does not
// replace.
func TestConfigureSkill1192_SaysWhatASwitchCosts(t *testing.T) {
	for _, client := range []string{"claude-code", "codex", "connector"} {
		body := strings.Join(strings.Fields(renderPluginSkill(configureSkill1192(t), client)), " ")
		for _, must := range []string{
			"**A remote model needs a clear yes first**",
			"stores 1024 numbers per note",
			"`vornikctl config reload` is **not** enough",
			"vornikctl memory reembed",
		} {
			assert.Contains(t, body, must, client)
		}
	}
}
