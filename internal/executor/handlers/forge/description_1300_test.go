package forge

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/executor"
	forgeapi "vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/secrets"
)

// GitHub #1300: the first live draft of a mission (#1299) repeated the issue,
// while the description its task had written went nowhere. The path through the
// daemon is tested in internal/missions/issue_1300_test.go.

func described(t *testing.T, title, text string) executor.SystemStepInput {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"change_request": map[string]any{"title": title, "text": text}})
	require.NoError(t, err)
	return executor.SystemStepInput{Step: &registry.WorkflowStep{DescriptionFrom: "describe"},
		StepResults: map[string]json.RawMessage{"describe": raw}}
}

func describing(t *testing.T) *OpenChangeRequestHandler {
	t.Helper()
	d, err := secrets.NewMultiDetector(secrets.Config{})
	require.NoError(t, err)
	return (&OpenChangeRequestHandler{}).WithSecretsDetector(d)
}

var mission1300 = forgeapi.ForgeJob{Kind: forgeapi.KindMission, Number: 7, Title: "Dripping tap", Body: "It drips."}

func TestDraftText_IsTheTasksOwn(t *testing.T) {
	title, body, commit := describing(t).draftText(context.Background(), described(t, "fix: the tap\n closes", "What went wrong:\n- the seal"), mission1300)
	require.Equal(t, "fix: the tap closes", title)
	require.True(t, strings.HasPrefix(body, "Refs #7.\n\n"), body)
	require.Contains(t, body, "a model wrote the description")
	require.Contains(t, body, "What went wrong:\n- the seal")
	require.Equal(t, "fix: the tap closes\n\nRefs #7", commit)
}

func TestDraftText_SaysTheTitleOnce(t *testing.T) {
	_, body, _ := describing(t).draftText(context.Background(), described(t, "fix: the tap", "# fix: the tap\n\nThe seal was worn."), mission1300)
	require.NotContains(t, body, "fix: the tap")
	require.True(t, strings.HasSuffix(body, "\n\nThe seal was worn."), body)
	_, body, _ = describing(t).draftText(context.Background(), described(t, "fix: the tap", "fix: the tap"), mission1300)
	require.True(t, strings.HasSuffix(body, "fix: the tap"), "a text of the title alone stays")
}

func TestDraftText_FallsBackToTheUsualText(t *testing.T) {
	good := described(t, "a title", "a text")
	noSetting := good
	noSetting.Step = &registry.WorkflowStep{}
	otherShape := good
	otherShape.StepResults = map[string]json.RawMessage{"describe": json.RawMessage(`{"change_request":"text"}`)}
	noResult := good
	noResult.StepResults = nil
	issue := mission1300
	issue.Kind = "issue"
	for name, tc := range map[string]struct {
		h   *OpenChangeRequestHandler
		in  executor.SystemStepInput
		job forgeapi.ForgeJob
	}{
		"no setting":          {describing(t), noSetting, mission1300},
		"no result":           {describing(t), noResult, mission1300},
		"another shape":       {describing(t), otherShape, mission1300},
		"no title":            {describing(t), described(t, " ", "a text"), mission1300},
		"no text":             {describing(t), described(t, "a title", "\u200b\n"), mission1300},
		"no detector":         {&OpenChangeRequestHandler{}, good, mission1300},
		"not a mission's job": {describing(t), good, issue},
	} {
		title, body, commit := tc.h.draftText(context.Background(), tc.in, tc.job)
		require.Equal(t, titleForJob(tc.job), title, name)
		require.Equal(t, bodyForJob(tc.job), body, name)
		require.Empty(t, commit, name)
	}
}

func TestDraftText_MasksSecretsAndCuts(t *testing.T) {
	token := "ghp_" + strings.Repeat("a1B2", 9)
	title, body, commit := describing(t).draftText(context.Background(),
		described(t, "fix "+token, "Clone https://bot:"+token+"@host/x. "+strings.Repeat("ř", maxDraftText)), mission1300)
	for _, s := range []string{title, body, commit} {
		require.NotContains(t, s, token)
	}
	require.True(t, strings.HasSuffix(body, "ř…"))
	title, _, _ = describing(t).draftText(context.Background(), described(t, strings.Repeat("ř", 200), "x"), mission1300)
	require.Equal(t, strings.Repeat("ř", maxDraftTitle)+"…", title)
}

func TestInertMarkdown_NothingActsOnTheForge(t *testing.T) {
	for in, want := range map[string]string{
		"Closes #12, fixes o/r#3 and GH-4":       "Closes # 12, fixes o/r# 3 and GH- 4",
		"#\u200b12 #\u00ad5":                     "# 12 # 5",
		"&#35;12 &#x23;12 &commat;eve a && b":    "&# 35;12 & #x23;12 & commat;eve a && b",
		"@eve, @o/team":                          "@ eve, @ o/team",
		"https://github.com/o/r/issues/5":        "https: //github.com/o/r/issues/5",
		"www.evil.example":                       "www .evil.example",
		"![x](//evil/p.png) [a][b]":              "![x] (//evil/p.png) [a] [b]",
		"[b]: //evil/p.png":                      "[b] : //evil/p.png",
		"<img src=x> <!-- hidden --> </details>": "< img src=x> < !-- hidden --> < /details>",
		"a <- b, x < 3, `ok`\n\t- item 12":       "a <- b, x < 3, `ok`\n\t- item 12",
		"a\u202eb\x1b[31m":                       "ab[31m",
	} {
		require.Equal(t, want, inertMarkdown(in))
		require.Equal(t, want, inertMarkdown(inertMarkdown(in)), "a second pass must find nothing left")
	}
}

// GitHub #1137: what only GitLab reads as a reference. GitHub's text stays as it was.
func TestInertOn_GitLab1137(t *testing.T) {
	const in = "Closes GL-4, [issue:5], [work_item:6] and !7; a[i:j], wow! 8"
	require.Equal(t, "Closes GL- 4, [ issue:5], [ work_item:6] and ! 7; a[ i:j], wow! 8", inertOn(forgeapi.ProviderGitLab, in))
	require.Equal(t, in, inertOn(forgeapi.ProviderGitHub, in))
}
