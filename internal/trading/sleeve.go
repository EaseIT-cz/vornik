package trading

import (
	"encoding/json"
	"strings"
)

// SleeveView returns calls with every position outside p's sleeve removed
// from the successful get_account_summary outputs (GitHub #1160; trading
// strategy catalogue design §3). The evidence gate and the rule engine read
// the tick's book from these outputs, so one filter gives both the sleeve's
// own holdings, counts and exposure. Without a sleeve calls come back
// unchanged. A snapshot whose positions cannot be read is marked failed, so
// both readers see an unreadable book: never the whole account, never a
// flat one.
func SleeveView(calls []ToolCall, p EntryPolicy) []ToolCall {
	if !p.Sleeve {
		return calls
	}
	out := make([]ToolCall, len(calls))
	copy(out, calls)
	for i, c := range out {
		if !c.OK || !strings.HasSuffix(c.Name, "get_account_summary") {
			continue
		}
		filtered, ok := sleevePositions(c.Output, p)
		out[i].Output, out[i].OK = filtered, ok
	}
	return out
}

// sleevePositions returns an account snapshot with only the sleeve's
// positions, or false when the snapshot or one of its rows cannot be read.
func sleevePositions(output string, p EntryPolicy) (string, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(output), &obj) != nil {
		return output, false
	}
	raw, present := obj["positions"]
	if !present {
		return output, true
	}
	var positions []map[string]json.RawMessage
	if json.Unmarshal(raw, &positions) != nil {
		return output, false
	}
	kept := make([]map[string]json.RawMessage, 0, len(positions))
	for _, pos := range positions {
		var sym string
		if json.Unmarshal(pos["symbol"], &sym) != nil {
			return output, false
		}
		if p.InSleeve(sym) {
			kept = append(kept, pos)
		}
	}
	obj["positions"], _ = json.Marshal(kept)
	b, err := json.Marshal(obj)
	if err != nil {
		return output, false
	}
	return string(b), true
}
