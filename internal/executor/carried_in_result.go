package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"vornik.io/vornik/internal/persistence"
)

// minMaskedCredential is the shortest captured value that is masked in a
// result. Below it, a match in ordinary text is more likely than the value.
const minMaskedCredential = 4

// maskCarriedCredentials takes the values that the task's tools issued for the
// person out of a step's result, before it is kept, sent or handed to a later
// step (GitHub #1388). The secrets check knows them only by shape and misses
// a short one; here the value itself is known. It covers the agent's own words
// and the tools' answers in the result, also when an earlier step of the run
// captured the value.
func (e *Executor) maskCarriedCredentials(ctx context.Context, task *persistence.Task, result []byte) []byte {
	if len(result) == 0 || len(e.toolCredentialMappings) == 0 || e.taskCredentialRepo == nil {
		return result
	}
	creds, err := e.taskCredentialRepo.ListByTaskLatestExecution(ctx, task.ID)
	if err != nil {
		e.logger.Error().Err(err).Str("task_id", task.ID).
			Msg("tool-credential: the captured values could not be read; the result is kept without masking them")
	}
	var forms []string
	for _, c := range creds {
		if len(c.Value) >= minMaskedCredential {
			forms = append(forms, CarriedCredentialForms(c.Value)...)
		}
	}
	if len(forms) == 0 {
		return result
	}
	return maskInJSON(result, func(s string) string {
		for _, form := range forms {
			s = strings.ReplaceAll(s, form, CarriedCredentialMarker)
		}
		return s
	})
}

// maskInJSON applies mask to every string of a JSON document, keys included. A
// number becomes the masked string only when the whole number is the value (a
// PIN). When nothing changes the bytes are not re-encoded; text that is not one
// JSON document is masked as text.
func maskInJSON(doc []byte, mask func(string) string) []byte {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return []byte(mask(string(doc)))
	}
	changed := false
	text := func(s string) string {
		masked := mask(s)
		changed = changed || masked != s
		return masked
	}
	var walk func(any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			return text(x)
		case json.Number:
			if mask(x.String()) == CarriedCredentialMarker {
				return text(x.String())
			}
		case []any:
			for i := range x {
				x[i] = walk(x[i])
			}
		case map[string]any:
			out := make(map[string]any, len(x))
			for k, member := range x {
				out[text(k)] = walk(member)
			}
			return out
		}
		return v
	}
	v = walk(v)
	if !changed {
		return doc
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte(mask(string(doc)))
	}
	return bytes.TrimSpace(out.Bytes())
}
