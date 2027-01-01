package missions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taintlineage"
)

// The taint rule (GitHub #1230; design 10.16): each message that brings
// outside text is stored with the sources of that text, and a task the mission
// creates starts with all of them.

// taskTools repeat titles, errors and results of tasks, also of tasks the
// mission did not start. They bring what those tasks read. Each prints the id
// of every task it shows, or was asked for one.
var taskTools = map[string]bool{
	"list_tasks": true, "get_task_status": true, "list_executions": true,
	"list_artifacts": true, "read_artifact": true,
}

// taskIDs finds the ids persistence.GenerateID makes for tasks.
var taskIDs = regexp.MustCompile(`task_[0-9]{14}_[0-9a-f]{16}`)

// maxSourceTasks bounds the trees read for one tool result.
const maxSourceTasks = 100

// toolSources grades the result of one tool call.
func (t *turn) toolSources(ctx context.Context, call chat.ToolCall, result string) []persistence.MissionSource {
	name := call.Function.Name
	switch {
	case name == toolIssues:
		if !strings.Contains(result, "<untrusted_content") {
			return nil // only counts or a refusal: our own words
		}
		return classified(call)
	case isOwnTool(name) || !t.allow(name) || result == heldRead:
		return nil // our own words, or the dispatcher's refusal
	case taskTools[name]:
		var args struct {
			TaskID string `json:"task_id"`
		}
		_ = json.Unmarshal([]byte(call.Function.Arguments), &args) // the tool refused what does not parse
		seen := map[string]bool{}
		for _, id := range append(taskIDs.FindAllString(result, -1), args.TaskID) {
			if id != "" {
				seen[id] = true
			}
		}
		if len(seen) > maxSourceTasks {
			return []persistence.MissionSource{unknownSource(name, "more than 100 tasks")}
		}
		ids := make([]string, 0, len(seen))
		for id := range seen {
			ids = append(ids, id)
		}
		return t.treeSources(ctx, name, ids...)
	case name == "memory_search" || strings.HasPrefix(name, "mcp__"):
		return classified(call)
	}
	return []persistence.MissionSource{unknownSource(name, "not graded")}
}

// heldRead answers a read that did not run.
const heldRead = "Not done: this mission has read text from outside, so it calls a connected tool only with values that stand word for word in the mission's instructions: a page address or a search text can carry data out. Give the work to a task with create_task, or ask the operator to put the address into the instructions or to clear the mission's sources."

// hold keeps a mission that read outside text from sending data out through a
// tool that only reads (GitHub #1708): what the model writes into an address or
// a search reaches whoever serves it. Nobody watches the turn, so it holds in
// every taint mode. The tools of Vornik itself reach nothing outside.
func (t *turn) hold(ctx context.Context, call chat.ToolCall) string {
	if !strings.HasPrefix(call.Function.Name, "mcp__") {
		return ""
	}
	if outside, err := t.readOutside(ctx); err == nil && !outside {
		return ""
	}
	args := json.NewDecoder(strings.NewReader(call.Function.Arguments))
	args.UseNumber()
	if fromCharter(t.m.Charter, args, 0) {
		if _, err := args.Token(); errors.Is(err, io.EOF) {
			return ""
		}
	}
	return heldRead
}

// fromCharter reads one value of a call's arguments and says whether all of it
// comes from the charter. It reads the text the server gets, so a name written
// twice is checked twice. The names at the top are the tool's own. A switch and
// a number of up to four characters pass there: a page or a limit. A longer
// number can be an account number, and a list of short ones spells anything.
func fromCharter(charter string, args *json.Decoder, depth int) bool {
	token, err := args.Token()
	if err != nil {
		return false
	}
	switch v := token.(type) {
	case json.Delim:
		if depth == 0 && v != '{' {
			return false
		}
		for args.More() {
			if v == '{' {
				name, err := args.Token()
				if err != nil || (depth > 0 && !inCharter(charter, fmt.Sprint(name))) {
					return false
				}
			}
			if !fromCharter(charter, args, depth+1) {
				return false
			}
		}
		_, err := args.Token() // the closing bracket
		return err == nil
	case bool, nil:
		return depth == 1
	case json.Number:
		return depth == 1 && len(v) <= 4 || depth > 0 && inCharter(charter, v.String())
	}
	return depth > 0 && inCharter(charter, fmt.Sprint(token))
}

// inCharter says whether text stands in the charter as whole words.
func inCharter(charter, text string) bool {
	words := strings.Fields(charter)
	bare := make([]string, len(words)) // without the marks a sentence puts around an address
	for i, w := range words {
		bare[i] = strings.Trim(w, "\"'`.,;:!?()[]<>*")
	}
	return text == "" || strings.Contains(" "+strings.Join(words, " ")+" ", " "+text+" ") ||
		strings.Contains(" "+strings.Join(bare, " ")+" ", " "+text+" ")
}

// classified names the source as the judge does when it looks for the text.
func classified(call chat.ToolCall) []persistence.MissionSource {
	return []persistence.MissionSource{taintlineage.MissionSource(
		taintlineage.Classify([]taintlineage.ToolCall{{Tool: call.Function.Name, Input: call.Function.Arguments}}))}
}

func isOwnTool(name string) bool {
	for _, tool := range ownTools {
		if tool.Function.Name == name {
			return true
		}
	}
	return false
}

// treeSources is what the trees of the tasks have read. Read it after the
// text it is for: a source recorded in between is then counted.
func (t *turn) treeSources(ctx context.Context, tool string, ids ...string) []persistence.MissionSource {
	rows, err := t.s.Missions.TaskTreeSources(ctx, t.m.ProjectID, ids)
	if err != nil {
		t.s.Log.Warn().Err(err).Str("mission_id", t.m.ID).Msg("missions: what a task has read could not be looked up; it counts as unknown")
		return []persistence.MissionSource{unknownSource(tool, "could not be read")}
	}
	out := make([]persistence.MissionSource, 0, len(rows))
	for _, row := range rows {
		if src, counts := taintlineage.MissionSourceFromRow(row); counts {
			out = append(out, src)
		} else {
			t.s.Log.Debug().Str("mission_id", t.m.ID).RawJSON("sources", row.UntrustedSources).Msg("missions: a task's record holds only local tools; the mission does not take it over")
		}
	}
	return out
}

// unknownSource holds a write where taint review is enforced.
func unknownSource(tool, why string) persistence.MissionSource {
	sources := []taintlineage.Source{{Tool: tool, Ref: why, Severity: taintlineage.SeverityUnknown}}
	return taintlineage.MissionSource(taintlineage.StepTaint{Used: true, MaxSeverity: taintlineage.SeverityUnknown,
		Sources: sources, FullHash: taintlineage.HashSources(sources)})
}

// questionNotice warns the operator when the question may repeat outside text.
func (t *turn) questionNotice(ctx context.Context) (string, error) {
	outside, err := t.readOutside(ctx)
	if err != nil {
		return "", err
	}
	if outside {
		return OutsideWarning + "\n\n" + t.s.clean(t.question), nil
	}
	return t.s.clean(t.question), nil
}

func (t *turn) readOutside(ctx context.Context) (bool, error) { return t.s.readOutside(ctx, t.m.ID) }

// readOutside says whether what the mission writes may repeat outside text: it
// has read a source above low, and nobody cleared it.
func (s *Service) readOutside(ctx context.Context, id string) (bool, error) {
	sources, err := s.Missions.Sources(ctx, id)
	if err != nil {
		return false, err
	}
	for _, src := range sources {
		st := taintlineage.StepTaintFromBlob(src.Sources, src.RequiresReview)
		if st.Ungradable || st.MaxSeverity > taintlineage.SeverityLow {
			return true, nil
		}
	}
	return false, nil
}
