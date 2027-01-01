package executor

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1388: masking changes the value, wherever it stands, and nothing else.
func TestMaskInJSON_1388_KeepsTheDocument(t *testing.T) {
	mask := func(s string) string { return strings.ReplaceAll(s, "1234", CarriedCredentialMarker) }
	for name, c := range map[string]struct{ in, want string }{
		"strings and lists":            {`{"list":["a 1234 b",{"deep":"1234"}],"none":null}`, `{"list":["a # b",{"deep":"#"}],"none":null}`},
		"a key":                        {`{"1234":true}`, `{"#":true}`},
		"a number that is the value":   {`{"pin":1234}`, `{"pin":"#"}`},
		"a number that holds it":       {`{"n":91234,"s":"1234"}`, `{"n":91234,"s":"#"}`},
		"a big number and markup":      {`{"big":9007199254740993,"s":"1234 <b>"}`, `{"big":9007199254740993,"s":"# <b>"}`},
		"nothing to mask, not touched": {`{ "b": 1,  "a": "x" }`, `{ "b": 1,  "a": "x" }`},
		"cut off":                      {`cut off "1234`, `cut off "#`},
		"text after the document":      {`{"a":"1234"} tail 1234`, `{"a":"#"} tail #`},
	} {
		require.Equal(t, strings.ReplaceAll(c.want, "#", CarriedCredentialMarker), string(maskInJSON([]byte(c.in), mask)), name)
	}
}
