package executor

import (
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1219 (agent runtime contract design §15; found at production
// 2026-12-21: `task submit --context-json '{"topic":…}'` on
// companion-research-gather researched the literal word "research", because
// only context.prompt reached the agent). A workflow's context_inputs reach
// the agent's user prompt as a bounded block; undeclared keys do not.

func taskWith(t *testing.T, ctx map[string]any) *persistence.Task {
	t.Helper()
	b, err := json.Marshal(map[string]any{"taskType": "research", "context": ctx})
	if err != nil {
		t.Fatal(err)
	}
	return &persistence.Task{ID: "task_1219", Payload: b}
}

// agentPrompt's step prompt avoids the word "research", the task type, so a
// test can tell the task-type fallback apart from the step's own words
// (code review 1189 F1).
func agentPrompt(t *testing.T, task *persistence.Task, keys []string) string {
	t.Helper()
	block, carried, _ := renderTaskInputs(task.Payload, keys)
	opts := &agentInputOpts{TaskInputs: block, TaskInputsCarried: carried}
	raw := buildAgentInput(task, "exec_1", "wf", "sw", "s1", "analyst", "Read the task inputs.", opts)
	var in struct {
		Context struct {
			Prompt string `json:"prompt"`
		} `json:"context"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	return in.Context.Prompt
}

func TestTaskInputsReachTheAgent_1219(t *testing.T) {
	keys := []string{"topic", "constraints", "depth"}
	p := agentPrompt(t, taskWith(t, map[string]any{"topic": "pgvector 1.0 changes", "constraints": map[string]any{"since": "2026-01"}, "secret_note": "never"}), keys)
	for _, want := range []string{"Task inputs (from the task's context):", "topic: pgvector 1.0 changes", `constraints: {"since":"2026-01"}`, "depth: (not given)"} {
		if !strings.Contains(p, want) {
			t.Errorf("the agent's prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "secret_note") || strings.Contains(p, "never") {
		t.Errorf("an undeclared key reached the prompt:\n%s", p)
	}
	if strings.Index(p, "topic:") < strings.Index(p, "Task inputs") {
		t.Error("the block is out of order")
	}
	if strings.Contains(p, "\nresearch\n") {
		t.Errorf("the task type stood in for the topic:\n%s", p)
	}
}

func TestTaskInputsWithAPrompt_1219(t *testing.T) {
	p := agentPrompt(t, taskWith(t, map[string]any{"prompt": "Summarise it.", "topic": "x"}), []string{"topic"})
	if !strings.Contains(p, "Summarise it.") || !strings.Contains(p, "topic: x") || strings.Index(p, "Summarise it.") > strings.Index(p, "topic: x") {
		t.Errorf("the prompt and then the block, expected:\n%s", p)
	}
}

func TestTaskInputsNoneCarriedKeepsTheFallback_1219(t *testing.T) {
	block, carried, notes := renderTaskInputs(taskWith(t, map[string]any{"topic": ""}).Payload, []string{"topic"})
	if carried || !strings.Contains(block, "topic: (not given)") || len(notes) != 1 {
		t.Fatalf("carried=%v notes=%v block=%q", carried, notes, block)
	}
	if p := agentPrompt(t, taskWith(t, map[string]any{}), []string{"topic"}); !strings.Contains(p, "research") {
		t.Errorf("with nothing carried the task-type fallback must stay:\n%s", p)
	}
}

func TestTaskInputsAreBounded_1219(t *testing.T) {
	long := strings.Repeat("é", 3000) // 6000 bytes, two bytes a rune
	keys := []string{"a", "b", "c", "d", "e"}
	ctx := map[string]any{}
	for _, k := range keys {
		ctx[k] = long
	}
	block, _, notes := renderTaskInputs(taskWith(t, ctx).Payload, keys)
	if len(block) > 16*1024 {
		t.Fatalf("block is %d bytes", len(block))
	}
	if !strings.Contains(block, "cut at 4 KiB") || !strings.Contains(block, "cut at 16 KiB") {
		t.Fatalf("the cuts are not said:\n%.300s", block)
	}
	if strings.ContainsRune(block, '\uFFFD') {
		t.Fatal("a cut split a rune")
	}
	if len(notes) == 0 {
		t.Fatal("no cut was reported for the log")
	}
}

func TestNoContextInputsNoBlock_1219(t *testing.T) {
	if block, _, _ := renderTaskInputs(taskWith(t, map[string]any{"topic": "x"}).Payload, nil); block != "" {
		t.Fatalf("a workflow declaring nothing got a block: %q", block)
	}
}

// A number beyond float64 was given, and reads as given (code review 1189 F4).
func TestTaskInputsHugeNumber_1219(t *testing.T) {
	block, carried, _ := renderTaskInputs([]byte(`{"context":{"n":1e999}}`), []string{"n"})
	if !carried || !strings.Contains(block, "n: 1e999") {
		t.Fatalf("carried=%v block=%q", carried, block)
	}
}
