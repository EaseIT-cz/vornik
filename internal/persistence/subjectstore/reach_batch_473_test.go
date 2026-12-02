package subjectstore

// Code review ef7c F6/F8 (GDPR design §4.24): a subject with many linked
// rows must not build one IN list per query past a driver's variable limit
// (999 on older SQLite builds), so the reach reads go through forBatches.

import (
	"reflect"
	"testing"
)

func TestForBatches473(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e"}
	var got [][]any
	var ins []string
	if err := forBatches(ids, 2, func(in string, args []any) error {
		got = append(got, args)
		ins = append(ins, in)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := [][]any{{"a", "b"}, {"c", "d"}, {"e"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("batches %v, want %v", got, want)
	}
	if ins[0] != "$1, $2" || ins[2] != "$1" {
		t.Errorf("placeholders %q: each batch numbers from $1", ins)
	}
	calls := 0
	_ = forBatches(nil, 2, func(string, []any) error { calls++; return nil })
	if calls != 0 {
		t.Errorf("no ids must run no query, ran %d", calls)
	}
}
