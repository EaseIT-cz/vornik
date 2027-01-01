package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1428: "left out" and "false" must stay two different values, on the
// way in and when a swarm file is written back (`vornikctl skill import`, the
// project wizard): the writer dropped every false.
func TestDelegationAllowed1428_ThreeValuesSurviveARewrite(t *testing.T) {
	const doc = "---\nswarmId: s1\nroles:\n" +
		"  - name: unset\n    runtime: {image: i}\n    permissions: {allowedTools: [file_read]}\n" +
		"  - name: denied\n    runtime: {image: i}\n    permissions: {delegationAllowed: false}\n" +
		"  - name: allowed\n    runtime: {image: i}\n    permissions: {delegationAllowed: true}\n---\n"
	check := func(data []byte) *Swarm {
		sw, err := ParseSwarmMarkdown(data, "s1.md")
		require.NoError(t, err)
		require.Nil(t, sw.Roles[0].Permissions.DelegationAllowed, "left out")
		require.False(t, sw.Roles[0].Permissions.DelegationDenied(), "left out means allowed")
		require.True(t, sw.Roles[1].Permissions.DelegationDenied())
		require.False(t, sw.Roles[2].Permissions.DelegationDenied())
		return sw
	}
	out, err := MarshalSwarmMarkdown(check([]byte(doc)))
	require.NoError(t, err)
	check(out)
	require.Equal(t, 2, strings.Count(string(out), "delegationAllowed"), string(out))
}

func TestDeniedDelegations1428(t *testing.T) {
	tree := func(t *testing.T, setting, pin, rolePrompt string) *Registry {
		dir := t.TempDir()
		for name, body := range map[string]string{
			"projects/p1.yaml": "projectId: p1\ndisplayName: P1\nswarmId: s1\ndefaultWorkflowId: w1\n",
			"swarms/s1.md": "---\nswarmId: s1\ndisplayName: S1\nroles:\n  - name: worker\n    runtime: {image: i}\n    permissions: {allowedTools: [file_read]" + setting + "}\n---\n\n# S1\n\n## Role prompts\n\n### worker\n\n" +
				rolePrompt + "\n",
			"workflows/w1.md": "---\nworkflowId: w1\ndisplayName: W1\nentrypoint: split\nsteps:\n  split:\n    type: agent\n    role: worker\n" + pin +
				"    on_success: done\nterminals:\n  done: {status: COMPLETED}\n---\n\n## Prompts\n\n### split\n\nAnswer with delegatedTasks.\n",
		} {
			path := filepath.Join(dir, name)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
		}
		r := New()
		require.NoError(t, r.Load(dir))
		return r
	}
	const denied = ", delegationAllowed: false"
	got := DeniedDelegations(tree(t, denied, "", "Work."))
	require.Len(t, got, 1)
	require.Contains(t, got[0], `workflow "w1" step "split"`)
	require.Contains(t, got[0], `role "worker" of swarm "s1"`)
	require.Len(t, DeniedDelegations(tree(t, denied, "    delegated_workflow: w1\n", "Emit delegatedTasks.")), 1, "the role's own prompt counts")

	require.Empty(t, DeniedDelegations(tree(t, "", "", "Work.")), "left out")
	require.Empty(t, DeniedDelegations(tree(t, ", delegationAllowed: true", "", "Work.")))
	require.Empty(t, DeniedDelegations(tree(t, denied, "    delegated_workflow: w1\n", "Work.")), "the step's own permission")

	// GitHub #1495: left out means allowed until 2027.2.
	asked, unset := UnsetDelegations(tree(t, "", "", "Work."))
	require.Len(t, asked, 1)
	require.Contains(t, asked[0], `workflow "w1" step "split"`)
	require.Equal(t, []string{"s1/worker"}, unset)
	asked, unset = UnsetDelegations(tree(t, "", "    delegated_workflow: w1\n", "Work."))
	require.Empty(t, asked, "nothing asks it")
	require.Equal(t, []string{"s1/worker"}, unset)
	for _, said := range []string{denied, ", delegationAllowed: true"} {
		asked, unset = UnsetDelegations(tree(t, said, "", "Work."))
		require.Empty(t, asked)
		require.Empty(t, unset, "the role says it")
	}
}

// No shipped workflow delegates through a role that may not.
func TestDeniedDelegations1428_ShippedConfigs(t *testing.T) {
	r := New()
	require.NoError(t, r.Load("../../configs"))
	require.NotEmpty(t, r.ListSwarms())
	require.Empty(t, DeniedDelegations(r))
	asked, _ := UnsetDelegations(r)
	require.Empty(t, asked, "no shipped workflow stops when the default changes")
}

// A skill bundle keeps an explicit false, so the installation that imports it
// denies too.
func TestDelegationAllowed1428_SurvivesASkillExport(t *testing.T) {
	skill := makeTestSkill()
	skill.Roles[0].Permissions.DelegationAllowed = new(bool)
	out, err := MarshalSwarmSkill(skill, MarshalSwarmSkillOpts{})
	require.NoError(t, err)
	back, err := ParseSwarmSkill(out, "s.md")
	require.NoError(t, err)
	require.True(t, back.Roles[0].Permissions.DelegationDenied(), string(out))
}
