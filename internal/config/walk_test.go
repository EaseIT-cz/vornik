package config

// #1118: tests for the shared walker (docs-publishing-design.md, Amendment
// 2026-12-14, "The change" §1). WalkLeaves keeps its behaviour; WalkKeys
// enters doc-tagged structs and, with openElements, list and map elements.

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readKeys reads a golden key file: one dotted key per line.
func readKeys(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	return strings.Fields(string(raw))
}

// diffKeys reports keys missing from got and keys got has that want lacks.
func diffKeys(want, got []string) (missing, extra []string) {
	w, g := map[string]bool{}, map[string]bool{}
	for _, k := range want {
		w[k] = true
	}
	for _, k := range got {
		g[k] = true
	}
	for _, k := range want {
		if !g[k] {
			missing = append(missing, k)
		}
	}
	for _, k := range got {
		if !w[k] {
			extra = append(extra, k)
		}
	}
	return missing, extra
}

func collectKeys(walk func(fn func(string, reflect.StructField, reflect.Value))) []string {
	var keys []string
	walk(func(k string, _ reflect.StructField, _ reflect.Value) { keys = append(keys, k) })
	return keys
}

// The golden file was written by WalkLeaves before the refactor onto
// walkFields; the refactor must not change a key or its order.
func TestWalkLeaves_GoldenKeysUnchanged_1118(t *testing.T) {
	want := readKeys(t, "testdata/walkleaves-config.txt")
	got := collectKeys(func(fn func(string, reflect.StructField, reflect.Value)) {
		WalkLeaves(reflect.ValueOf(DefaultConfig()).Elem(), fn)
	})
	assert.Equal(t, want, got, "WalkLeaves on DefaultConfig() must yield the golden keys in order")
	assert.Len(t, got, 560) // 538 at #1118; +1 for #1311 (taint_lineage.include_subtasks); +1 for #1288 (taint_lineage.judge_model); +1 for #1291 (runtime.agent_image_update); -1 for #1120 (chat.system_prompt); +1 for #1045 (instance_role); +2 for #1069 (instinct.admission.replay_verified, max_replays); +2 for #1203 (retention.backup_dir, backup_keep); +1 for #1228 (chat.router.client_list_providers); +5 for #1237 (chat.router.anthropic); +1 for #819 (chat.router.endpoints); +1 for #1230 (missions.enabled); +1 for #1191 (memory.embedding_shorten); +2 for #1318 (memory.search_candidates_per_arm, recall_hint_without_reranker); +3 for #992 (agent_admin.previews_enabled, preview_usd, previews_per_day); +1 for #1543 (runtime.project_workspace_shared)
}

// The golden file is the output of a one-off measuring program written before
// WalkKeys existed (its method is in docs-publishing-design.md, Amendment
// 2026-12-14, "As built"), so WalkKeys is checked against an independent
// enumeration rather than its own output.
func TestWalkKeys_MatchesIndependentEnumeration_1118(t *testing.T) {
	want := readKeys(t, "testdata/walkkeys-config.txt")
	got := collectKeys(func(fn func(string, reflect.StructField, reflect.Value)) {
		WalkKeys(reflect.ValueOf(DefaultConfig()).Elem(), true, fn)
	})
	missing, extra := diffKeys(want, got)
	assert.Empty(t, missing, "keys the measuring program found that WalkKeys does not")
	assert.Empty(t, extra, "keys WalkKeys yields that the measuring program did not")
	assert.Equal(t, want, got, "same keys in the same (declaration, depth-first) order")
	assert.Len(t, got, 728) // 693 at #1118; +1 for #1311 (taint_lineage.include_subtasks); +1 for #1288 (taint_lineage.judge_model); +2 for #1112 (member_default.tools, member_projects[].tools); -1 for #1120 (chat.system_prompt); +2 for #1109 (remember_default_ttl_days on both); +1 for #1045 (instance_role); +2 for #1069 (instinct.admission.replay_verified, max_replays); +1 for #1142 (companion.author_attribution); +2 for #1203 (retention.backup_dir, backup_keep); +1 for #1228 (chat.router.client_list_providers); +5 for #1237 (chat.router.anthropic); +7 for #819 (chat.router.endpoints[], routes[].strip_prefix); +1 for #1230 (missions.enabled); +1 for #1191 (memory.embedding_shorten); +1 for #1259 (model_limits[].reasoning_budget_tokens); +1 for #1289 (mcp.servers[].guarded_writes); +1 for #1291 (runtime.agent_image_update); +2 for #1318 (memory.search_candidates_per_arm, recall_hint_without_reranker); +3 for #992 (agent_admin.previews_enabled, preview_usd, previews_per_day); +1 for #1543 (runtime.project_workspace_shared)
}

// Fixture types for the walk rules.
type walkWrapper struct{ D int } // exported but no yaml name: IsLeafStruct

type walkElem struct {
	URL  string `yaml:"url"`
	Port int    `yaml:"port"`
}

type walkTagged struct {
	Inner string `yaml:"inner"`
}

type walkUntagged struct {
	Deep string `yaml:"deep"`
}

type walkNode struct {
	Name     string     `yaml:"name"`
	Children []walkNode `yaml:"children"`
	Any      any        `yaml:"any"`
}

type walkFixture struct {
	Plain    string              `yaml:"plain"`
	Wrapper  walkWrapper         `yaml:"wrapper"`
	Tagged   walkTagged          `yaml:"tagged" doc:"a documented section"`
	Untagged walkUntagged        `yaml:"untagged"`
	List     []walkElem          `yaml:"list"`
	Map      map[string]walkElem `yaml:"map"`
	Strings  []string            `yaml:"strings"`
	Ptr      *walkUntagged       `yaml:"ptr"`
	Node     walkNode            `yaml:"node"`
	Skipped  string              `yaml:"-"`
	NoYAML   string              // exported, no yaml tag: not a key
}

func TestWalkKeys_Rules_1118(t *testing.T) {
	v := reflect.ValueOf(walkFixture{})

	open := collectKeys(func(fn func(string, reflect.StructField, reflect.Value)) { WalkKeys(v, true, fn) })
	assert.Equal(t, []string{
		"plain",
		"wrapper",       // IsLeafStruct: one key
		"tagged.inner",  // a doc tag is not a stop
		"untagged.deep", // untagged struct entered
		"list[].url",    // list element entered
		"list[].port",   //
		"map[].url",     // map element entered
		"map[].port",    //
		"strings",       // list of non-structs: one key
		"ptr.deep",      // nil pointer walked as its zero value
		"node.name",     //
		"node.children", // walkNode repeated on its own path: not re-entered, one key
		"node.any",      // interface: one key, never entered
	}, open)

	closed := collectKeys(func(fn func(string, reflect.StructField, reflect.Value)) { WalkKeys(v, false, fn) })
	assert.Equal(t, []string{
		"plain", "wrapper", "tagged.inner", "untagged.deep",
		"list", "map", "strings", "ptr.deep",
		"node.name", "node.children", "node.any",
	}, closed, "with lists and maps closed, a list or map is one key")

	leaves := collectKeys(func(fn func(string, reflect.StructField, reflect.Value)) { WalkLeaves(v, fn) })
	assert.Equal(t, []string{
		"plain", "wrapper", "tagged", "untagged.deep",
		"list", "map", "strings", "ptr.deep",
		"node.name", "node.children", "node.any",
	}, leaves, "WalkLeaves still stops at a doc-tagged struct")
}

// A struct type that contains itself through a pointer: both walks must
// terminate. The path guard is new for WalkLeaves, so it gets its own test.
type walkSelf struct {
	Name string    `yaml:"name"`
	Next *walkSelf `yaml:"next"`
}

func TestWalk_SelfReferentialTypeTerminates_1118(t *testing.T) {
	v := reflect.ValueOf(walkSelf{})
	// The repeated type is not re-entered; its field is still a key.
	assert.Equal(t, []string{"name", "next"}, collectKeys(func(fn func(string, reflect.StructField, reflect.Value)) { WalkLeaves(v, fn) }))
	assert.Equal(t, []string{"name", "next"}, collectKeys(func(fn func(string, reflect.StructField, reflect.Value)) { WalkKeys(v, true, fn) }))
}

// Regression guard for UnknownKeys' switch onto WalkKeys (#1118): it passes
// before and after. A misspelt key under a doc-tagged section that does not
// decode itself (companion) is reported; a key under a list element, a map
// element, or a self-decoding section (artifacts, telemetry) is not.
func TestUnknownKeys_TaggedSectionsAndElementsAfterWalkKeys_1118(t *testing.T) {
	raw := []byte(`
companion:
  misspelt_key_1118: true
mcp:
  servers:
    - name: x
      not_a_server_field_1118: 1
runtime:
  agent_llm:
    model_limits:
      some-model: {not_a_limit_1118: 1}
artifacts:
  alias_the_section_may_accept_1118: 1
telemetry:
  alias_the_section_may_accept_1118: 1
`)
	got, err := UnknownKeys(raw)
	require.NoError(t, err)
	assert.Equal(t, []string{"companion.misspelt_key_1118"}, got)
}

// WalkKeysTree reports each container it enters before the container's keys.
func TestWalkKeysTree_ReportsContainersFirst_1118(t *testing.T) {
	var got []string
	WalkKeysTree(reflect.ValueOf(walkFixture{}), true,
		func(k string, _ reflect.StructField, _ reflect.Value) { got = append(got, "enter "+k) },
		func(k string, _ reflect.StructField, _ reflect.Value) { got = append(got, k) })
	assert.Equal(t, []string{
		"plain", "wrapper",
		"enter tagged", "tagged.inner",
		"enter untagged", "untagged.deep",
		"enter list", "list[].url", "list[].port",
		"enter map", "map[].url", "map[].port",
		"strings",
		"enter ptr", "ptr.deep",
		"enter node", "node.name", "node.children", "node.any",
	}, got)
}

func TestTopLevelKey_StripsTheElementMarker_1118(t *testing.T) {
	assert.Equal(t, "named_secrets", TopLevelKey("named_secrets[].name"))
	assert.Equal(t, "chat", TopLevelKey("chat.router.routes[].queue_depth"))
	assert.Equal(t, "plain", TopLevelKey("plain"))
}
