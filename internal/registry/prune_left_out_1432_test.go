package registry

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// GitHub #1432: the file writer dropped every zero, so a setting an operator
// had switched off was on again after a save.

// fillZeros1432 gives every pointer, list and map below v one zero element, so
// that each setting for which "left out" and zero differ holds a chosen zero.
// It returns how many pointers to a scalar it set.
func fillZeros1432(v reflect.Value, onPath map[reflect.Type]bool) int {
	n := 0
	switch v.Kind() {
	case reflect.Pointer:
		if onPath[v.Type().Elem()] {
			return 0 // a recursive type
		}
		v.Set(reflect.New(v.Type().Elem()))
		if k := v.Elem().Kind(); k != reflect.Struct && k != reflect.Map && k != reflect.Slice {
			return 1
		}
		n += fillZeros1432(v.Elem(), onPath)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		n += fillZeros1432(v.Index(0), onPath)
	case reflect.Map:
		entry := reflect.New(v.Type().Elem()).Elem()
		n += fillZeros1432(entry, onPath)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(reflect.ValueOf("k").Convert(v.Type().Key()), entry)
	case reflect.Interface:
		v.Set(reflect.ValueOf(false)) // free-form: additionalProperties: false
	case reflect.Struct:
		if onPath[v.Type()] {
			return 0
		}
		onPath[v.Type()] = true
		defer delete(onPath, v.Type())
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if f.Anonymous || strings.Contains(f.Tag.Get("yaml"), "inline") {
				panic(v.Type().String() + "." + f.Name + " is inlined: teach fieldByYAMLKey to look into it")
			}
			if f.IsExported() && f.Tag.Get("yaml") != "-" {
				n += fillZeros1432(v.Field(i), onPath)
			}
		}
	}
	return n
}

// Walks every setting of the three files and the skill bundle. A new setting
// for which left out and zero differ, and which its writer loses, fails here.
func TestWriters1432_KeepEveryZeroThatDiffersFromLeftOut(t *testing.T) {
	frontmatter := func(data []byte, err error) ([]byte, error) {
		if err != nil {
			return nil, err
		}
		_, rest, _ := strings.Cut(string(data), "---\n")
		fm, _, _ := strings.Cut(rest, "\n---\n")
		return []byte(fm), nil
	}
	for _, tc := range []struct {
		name  string
		file  any
		write func(any) ([]byte, error)
	}{
		{"swarm", &Swarm{}, func(v any) ([]byte, error) {
			sw := v.(*Swarm)
			sw.ID = "s1"
			// The writer leaves out what the loader derives from outputSchema.
			sw.Roles[0].RequiredOutputKeys, sw.Roles[0].PlausibilityRules = nil, nil
			return frontmatter(MarshalSwarmMarkdown(sw))
		}},
		{"workflow", &Workflow{}, func(v any) ([]byte, error) {
			wf := v.(*Workflow)
			wf.ID = "w1"
			// One step with branches and one with attempts, which the loader
			// makes into branches: a step has one of the two (#1497).
			branches, attempts := wf.Steps["k"], wf.Steps["k"]
			branches.Attempts, attempts.Branches = nil, nil
			wf.Steps = map[string]WorkflowStep{"k": branches, "attempts": attempts}
			return frontmatter(MarshalWorkflowMarkdown(wf))
		}},
		{"skill", &swarmSkillEnvelope{}, func(v any) ([]byte, error) {
			return marshalEnvelopePruned(v.(*swarmSkillEnvelope))
		}},
		{"project", &Project{}, yaml.Marshal}, // as the project wizard writes it
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := fillZeros1432(reflect.ValueOf(tc.file).Elem(), map[reflect.Type]bool{})
			require.Positive(t, set, "no setting was examined")
			out, err := tc.write(tc.file)
			require.NoError(t, err)
			back := reflect.New(reflect.TypeOf(tc.file).Elem()).Interface()
			require.NoError(t, yaml.Unmarshal(out, back), string(out))
			require.Equal(t, tc.file, back)
		})
	}
}

func TestMarshalSwarm1432_KeepsTheAssistantOffSwitch(t *testing.T) {
	const doc = "---\nswarmId: s1\nconfig_assistant_enabled: false\nroles:\n  - name: worker\n    runtime:\n      image: i\n      envVars: {EMPTY: \"\"}\n" +
		"    plausibilityRules:\n      - when: {approved: false}\n        require: [reason]\n---\n"
	sw, err := ParseSwarmMarkdown([]byte(doc), "s1.md")
	require.NoError(t, err)
	out, err := MarshalSwarmMarkdown(sw)
	require.NoError(t, err)
	back, err := ParseSwarmMarkdown(out, "s1.md")
	require.NoError(t, err)
	require.NotNil(t, back.ConfigAssistantEnabled, string(out))
	require.False(t, *back.ConfigAssistantEnabled)
	require.Equal(t, sw.Roles, back.Roles)
	require.NotContains(t, string(out), "maxTokens", "a plain zero is still left out")
	require.NotContains(t, string(out), "allowedTools")
}

func TestMarshalWorkflow1432_KeepsWhatWasSwitchedOff(t *testing.T) {
	wf := makeTestSkill().Workflow
	no := false
	wf.ConfigAssistantEnabled, wf.Pedantic, wf.IngestOutputArtifacts = &no, &no, &no
	wf.Broker = &WorkflowBroker{InputSchema: map[string]any{"type": "object", "additionalProperties": false}}
	out, err := MarshalWorkflowMarkdown(wf)
	require.NoError(t, err)
	for _, line := range []string{"config_assistant_enabled: false", "pedantic: false", "ingest_output_artifacts: false", "additionalProperties: false"} {
		require.Contains(t, string(out), line)
	}
}

// A file that leaves these settings out is written without them, as before.
func TestMarshal1432_LeftOutStaysLeftOut(t *testing.T) {
	skill := makeTestSkill()
	sw, err := MarshalSwarmMarkdown(&Swarm{ID: "s1", Roles: skill.Roles})
	require.NoError(t, err)
	wf, err := MarshalWorkflowMarkdown(skill.Workflow)
	require.NoError(t, err)
	bundle, err := MarshalSwarmSkill(skill, MarshalSwarmSkillOpts{})
	require.NoError(t, err)
	for _, out := range []string{string(sw), string(wf), string(bundle)} {
		for _, no := range []string{": false", ": null", ": 0\n", ": \"\"", ": []", ": {}"} {
			require.False(t, strings.Contains(out, no), "%q in\n%s", no, out)
		}
	}
}
