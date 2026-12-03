package pathq

// Acceptance suite for rw-05-path-query (benchmark design, amendment
// #260/#790; §12.24). Written from the task's specification, never shown to
// the agents. Pinned API (all in the prompt):
//   func Query(doc any, path string) ([]any, error)
// doc is what encoding/json decodes into an any. Paths start with "$";
// segments are ".name", "[n]", "[*]" and "..name". An object's children are
// visited in sorted key order, an array's in index order; for "..name" a
// node's own match comes before the matches inside it, and a matched value is
// searched too. A missing key or an index past the end is no match, not an
// error; a malformed path is an error.

import (
	"encoding/json"
	"reflect"
	"testing"
)

func accDoc(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func accQuery(t *testing.T, doc, path string) []any {
	t.Helper()
	got, err := Query(accDoc(t, doc), path)
	if err != nil {
		t.Fatalf("Query(%q): %v", path, err)
	}
	return got
}

func accEq(t *testing.T, doc, path, want string) {
	t.Helper()
	got := accQuery(t, doc, path)
	var w []any
	_ = json.Unmarshal([]byte(want), &w)
	if len(got) == 0 && len(w) == 0 {
		return
	}
	if !reflect.DeepEqual(got, w) {
		t.Errorf("Query(%s) = %v, want %v", path, got, w)
	}
}

const accD = `{"a":{"b":1},"arr":["x","y","z"],"obj":{"z":3,"m":2,"a":1}}`

func TestAcceptance_NamesAndIndexes(t *testing.T) {
	accEq(t, accD, "$.a.b", `[1]`)
	accEq(t, accD, "$.arr[1]", `["y"]`)
	accEq(t, accD, "$", `[`+accD+`]`)
}

func TestAcceptance_MissingIsNoMatchNotAnError(t *testing.T) {
	for _, p := range []string{"$.arr[5]", "$.nope", "$.a.b.c", "$.obj[0]", "$.arr.x"} {
		if got := accQuery(t, accD, p); len(got) != 0 {
			t.Errorf("Query(%s) = %v, want no match", p, got)
		}
	}
}

func TestAcceptance_WildcardsFollowTheDefinedOrder(t *testing.T) {
	accEq(t, accD, "$.arr[*]", `["x","y","z"]`)
	accEq(t, accD, "$.obj[*]", `[1,2,3]`) // sorted keys a, m, z
}

func TestAcceptance_RecursiveDescentIsInDocumentOrder(t *testing.T) {
	d := `{"c":[{"name":3}],"a":{"b":{"name":2},"name":1},"name":0}`
	accEq(t, d, "$..name", `[0,1,2,3]`)
	accEq(t, d, "$..b.name", `[2]`)
	accEq(t, `{"name":{"name":5}}`, "$..name", `[{"name":5},5]`)
}

func TestAcceptance_MalformedPathsAreErrors(t *testing.T) {
	for _, p := range []string{"", "a.b", "$.", "$[x]", "$[-1]", "$..", "$.a[", "$a"} {
		if _, err := Query(accDoc(t, accD), p); err == nil {
			t.Errorf("Query(%q) accepted a malformed path", p)
		}
	}
}
