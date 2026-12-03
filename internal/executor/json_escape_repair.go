package executor

import "encoding/json"

// repairJSONEscapes turns every backslash escape JSON does not define, inside
// a JSON string, into a literal backslash followed by the same byte: `\[`
// becomes `\\[`, which decodes to the two characters the model wrote
// (GitHub #995, step-result payload normalization design §2). JSON defines
// eight escapes (RFC 8259 §7): " \ / b f n r t, and u with four hex digits.
//
// Strings are tracked the way extractLastJSONObject tracks them: a backslash
// always consumes the next byte, so an undefined escape cannot end a string
// or start one, and an escaped quote stays inside it. A backslash OUTSIDE a
// string is left alone: that is not a string escape, so the parse error
// stands (review adf1 F3). It returns the input itself when nothing needed
// repair.
//
// Callers run it only after a parse failed, so valid JSON is never rewritten.
func repairJSONEscapes(b []byte) ([]byte, int) {
	var out []byte
	n := 0
	inString := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if !inString {
			if c == '"' {
				inString = true
			}
			if out != nil {
				out = append(out, c)
			}
			continue
		}
		switch c {
		case '"':
			inString = false
		case '\\':
			if i+1 < len(b) && definedEscape(b[i+1:]) {
				if out != nil {
					out = append(out, c, b[i+1])
				}
				i++
				continue
			}
			if out == nil {
				out = append(make([]byte, 0, len(b)+8), b[:i]...)
			}
			out = append(out, '\\', '\\')
			n++
			continue
		}
		if out != nil {
			out = append(out, c)
		}
	}
	if n == 0 {
		return b, 0
	}
	return out, n
}

// definedEscape reports whether rest (the bytes after a backslash) starts a
// JSON-defined escape.
func definedEscape(rest []byte) bool {
	switch rest[0] {
	case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		return true
	case 'u':
		if len(rest) < 5 {
			return false
		}
		for _, h := range rest[1:5] {
			if !isHexDigit(h) {
				return false
			}
		}
		return true
	}
	return false
}

// unmarshalRepaired unmarshals b into v, retrying once with undefined escapes
// repaired when the first parse fails (design §2 item 2). It returns the first
// error when the repaired parse fails too. The gate counts repairs itself
// (GateEvalTrace.EscapeRepairs).
func unmarshalRepaired(b []byte, v any) error {
	err := json.Unmarshal(b, v)
	if err == nil {
		return nil
	}
	fixed, n := repairJSONEscapes(b)
	if n == 0 || json.Unmarshal(fixed, v) != nil {
		return err
	}
	return nil
}

func isHexDigit(h byte) bool {
	return h >= '0' && h <= '9' || h >= 'a' && h <= 'f' || h >= 'A' && h <= 'F'
}
