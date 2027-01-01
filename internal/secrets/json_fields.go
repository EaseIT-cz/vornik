package secrets

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// GitHub #1458, #1498. A match can reach over the quotes of a JSON text: two
// shipped rules do (the AWS rule takes the label, the quotes and the value, and
// the address rule runs on until an @ in a later field), and an operator's own
// rule may. It can also be a number, or end inside an escape. One marker over
// such a match left a text that is no JSON, or made two fields into one. In a
// JSON text Redact therefore replaces the strings and numbers that a match
// touches, one by one. What a rule matches does not change, because allowlists,
// samples and scan-history use the match.

// crossesFields names the shipped rules that can match across JSON strings.
var crossesFields = map[string]bool{typeAWSSecretKey: true, typeConnectionString: true}

const (
	typeAWSSecretKey     = "aws_secret_key"
	typeConnectionString = "connection_string"
)

// fieldName is a key that reads as the name of a field. Any other key may hold
// a secret, such as "user:password".
var fieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_. -]{0,39}$`)

// awsLabel is a value that only names the secret, as in
// {"name":"aws_secret","v":"…"}.
var awsLabel = regexp.MustCompile(`(?i)^[a-z_. -]*(?:aws|secret|sk)[a-z_. -]*$`)

// withinFields cuts each finding into the parts to replace, one for each string,
// number, true, false or null it touches. A text that is not one JSON value is
// left to the findings as they are.
func withinFields(text []byte, findings []Finding) []Finding {
	if len(findings) == 0 || !json.Valid(text) {
		return findings
	}
	fields := jsonFields(text, nil, `"`, nil)
	out := make([]Finding, 0, len(findings))
	for _, f := range findings {
		out = append(out, cutAtFields(text, f, fields)...)
	}
	return out
}

// cutAtFields returns nothing for a match of punctuation alone: it holds no secret.
func cutAtFields(text []byte, f Finding, fields []jsonField) (out []Finding) {
	first := sort.Search(len(fields), func(i int) bool { return fields[i].end > f.Start })
	last := first + sort.Search(len(fields)-first, func(i int) bool { return fields[first+i].start >= f.End }) - 1
	for i := first; i <= last; i++ {
		s, part := fields[i], f
		part.quote = s.quote
		if s.quote != "" { // a number is replaced whole, by a string
			part.Start, part.End = s.start, s.end
		} else {
			part.Start, part.End = s.cut(max(s.start, f.Start)), s.cut(min(s.end, f.End))
		}
		// The secret ends the match of a shipped rule, so what stands before the
		// last part can be a label. Of an operator's rule nothing is known, and in
		// joined findings another rule's secret may hide: all of those goes.
		if i < last && crossesFields[f.Type] && !f.joined &&
			(s.quote != "" || isFieldLabel(f.Type, text[part.Start:part.End], s.key)) {
			continue
		}
		out = append(out, part)
	}
	return out
}

// isFieldLabel reports whether a part before the last one names a field and
// holds no secret. In doubt it is a secret.
func isFieldLabel(rule string, part []byte, key bool) bool {
	if key {
		return fieldName.Match(part)
	}
	return rule == typeAWSSecretKey && awsLabel.Match(part)
}

// jsonField is the inside of one JSON string, or a number, true, false or null,
// as offsets into the scanned text.
type jsonField struct {
	start, end int
	key        bool
	escapes    [][2]int // where the string's escapes begin and end
	quote      string   // for a value that is no string: the quotes a string has there
}

// cut moves an offset that is inside an escape to the escape's end.
func (s jsonField) cut(at int) int {
	i := sort.Search(len(s.escapes), func(i int) bool { return s.escapes[i][1] > at })
	if i < len(s.escapes) && s.escapes[i][0] < at {
		return s.escapes[i][1]
	}
	return at
}

// between is what stands between the values of a JSON text.
const between = " \t\r\n{}[],:"

// jsonFields appends the strings and other values of the valid JSON text to out,
// in order. A string that is itself JSON with strings gives those instead. at
// maps an offset in text to one in the scanned text; nil when text is that text.
// quote is how a quotation mark of text is written in the scanned text.
func jsonFields(text []byte, at []int, quote string, out []jsonField) []jsonField {
	offset := func(i int) int {
		if at == nil {
			return i
		}
		return at[i]
	}
	for i := 0; i < len(text); i++ {
		if strings.IndexByte(between, text[i]) >= 0 {
			continue
		}
		start := i
		if text[i] != '"' {
			for i < len(text) && strings.IndexByte(between, text[i]) < 0 {
				i++
			}
			out = append(out, jsonField{start: offset(start), end: offset(i), quote: quote})
			continue
		}
		start++
		end, escapes := stringEnd(text, start, offset)
		i = end
		if len(escapes) > 0 {
			inner, innerAt := unescape(text, start, end, offset)
			if bytes.IndexByte(inner, '"') >= 0 && json.Valid(inner) {
				within := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(quote)
				out = jsonFields(inner, innerAt, within, out)
				continue
			}
		}
		rest := bytes.TrimLeft(text[end+1:], " \t\r\n")
		out = append(out, jsonField{start: offset(start), end: offset(end), key: len(rest) > 0 && rest[0] == ':', escapes: escapes})
	}
	return out
}

// stringEnd returns where the JSON string that begins at start ends, and its
// escapes as offsets into the scanned text.
func stringEnd(text []byte, start int, offset func(int) int) (end int, escapes [][2]int) {
	for end = start; text[end] != '"'; {
		if text[end] != '\\' {
			end++
			continue
		}
		n := 2
		if text[end+1] == 'u' {
			n = 6
		}
		escapes = append(escapes, [2]int{offset(end), offset(end + n)})
		end += n
	}
	return end, escapes
}

// unescape decodes the inside of a JSON string, text[start:end], and gives for
// each byte of the result, and for its end, the offset it came from.
func unescape(text []byte, start, end int, offset func(int) int) ([]byte, []int) {
	out := make([]byte, 0, end-start)
	at := make([]int, 0, end-start+1)
	for i := start; i < end; {
		n, dec := 1, text[i:i+1]
		if text[i] == '\\' {
			n = 2
			switch text[i+1] {
			case 'n':
				dec = []byte{'\n'}
			case 'r':
				dec = []byte{'\r'}
			case 't':
				dec = []byte{'\t'}
			case 'b':
				dec = []byte{'\b'}
			case 'f':
				dec = []byte{'\f'}
			case 'u':
				n = 6
				r, _ := strconv.ParseUint(string(text[i+2:i+6]), 16, 16) // valid JSON has four hex digits
				dec = utf8.AppendRune(nil, rune(r))                      // half of a pair becomes U+FFFD: no quote either way
			default:
				dec = text[i+1 : i+2]
			}
		}
		for range dec {
			at = append(at, offset(i))
		}
		out = append(out, dec...)
		i += n
	}
	return out, append(at, offset(end))
}
