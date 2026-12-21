package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Task inputs (GitHub #1219, agent runtime contract design §15): a workflow's
// context_inputs name the task context keys its agents read. They reach the
// agent's user prompt as one bounded block; an undeclared key reaches no
// agent.

const (
	taskInputValueMax = 4 * 1024
	taskInputBlockMax = 16 * 1024
	taskInputsHeader  = "Task inputs (from the task's context):"

	taskInputValueCutNotice = " […cut at 4 KiB]"
	taskInputsCutNotice     = "\n[…the remaining inputs are cut at 16 KiB]"
)

// renderTaskInputs builds the block for the declared keys, in their order.
// carried reports whether any declared key had a value; notes name each
// missing key and each cut, for the executor's log. No keys, no block.
func renderTaskInputs(payload []byte, keys []string) (block string, carried bool, notes []string) {
	if len(keys) == 0 {
		return "", false, nil
	}
	var p struct {
		Context map[string]json.RawMessage `json:"context"`
	}
	_ = json.Unmarshal(payload, &p) // an unparsable payload: every key reads "(not given)"
	var b strings.Builder
	b.WriteString(taskInputsHeader)
	for _, k := range keys {
		v, ok := taskInputValue(p.Context[k])
		if !ok {
			notes = append(notes, "task input "+k+" not given")
			b.WriteString("\n" + k + ": (not given)")
			continue
		}
		carried = true
		if len(v) > taskInputValueMax {
			v = cutRunes(v, taskInputValueMax-len(taskInputValueCutNotice)) + taskInputValueCutNotice
			notes = append(notes, "task input "+k+" cut at 4 KiB")
		}
		line := "\n" + k + ": " + v
		// The cut notice fits inside the bound (code review 1189 F2).
		if b.Len()+len(line)+len(taskInputsCutNotice) > taskInputBlockMax {
			b.WriteString(taskInputsCutNotice)
			notes = append(notes, fmt.Sprintf("task inputs cut at 16 KiB before %s", k))
			break
		}
		b.WriteString(line)
	}
	return b.String(), carried, notes
}

// taskInputValue renders one context value: a string as is, anything else as
// compact JSON. Absent, null and the empty string are "not given".
func taskInputValue(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, s != ""
	}
	// Compact through json.Compact, not a decode: a number beyond float64
	// (1e999) was given and must not read "(not given)" (code review 1189 F4).
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		return "", false
	}
	return out.String(), true
}

// payloadHasPrompt reports whether the task's context carries a prompt.
func payloadHasPrompt(payload []byte) bool {
	var p struct {
		Context struct {
			Prompt string `json:"prompt"`
		} `json:"context"`
	}
	return json.Unmarshal(payload, &p) == nil && p.Context.Prompt != ""
}
