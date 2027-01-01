package datasubject

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1397: the records of work and the rows nobody links by hand. The
// store's side is TestIntegrationErase1397_* in internal/persistence/postgres.

func TestMaskWork(t *testing.T) {
	ids := []string{"Zoë Quill", "zoe@example.com", "7312904455"}
	for name, c := range map[string]struct {
		text   string
		isJSON bool
		want   string
	}{
		"plain":                    {"ask zoë quill now", false, "ask [person removed] now"},
		"nothing to mask":          {"ask Bob", false, "ask Bob"},
		"empty":                    {"", true, ""},
		"JSON value":               {`{"a":["Zoë Quill"]}`, true, `{"a":["[person removed]"]}`},
		"JSON key":                 {`{"zoe@example.com":1}`, true, `{"[person removed]":1}`},
		"escaped letters":          {`{"a":"Zo\u00eb Quill"}`, true, `{"a":"[person removed]"}`},
		"chat number":              {`{"chat":7312904455,"n":73129044551}`, true, `{"chat":0,"n":73129044551}`},
		"group chat number":        {`{"chat":-7312904455}`, true, `{"chat":0}`},
		"JSON in a JSON string":    {`{"a":"{\"who\":\"Zo\\u00eb Quill\"}"}`, true, `{"a":"{\"who\":\"[person removed]\"}"}`},
		"untouched JSON as it was": {`{ "b" : 2, "a" : 1 }`, true, `{ "b" : 2, "a" : 1 }`},
		"spelt in another way":     {"zoe%40example.com wrote", false, maskToken},
	} {
		got, ok := maskWork(c.text, c.isJSON, ids, false)
		if !ok || got != c.want {
			t.Errorf("%s: %q %v, want %q", name, got, ok, c.want)
		}
	}
	// Two keys that would become one, and text that is no JSON: kept, and said.
	for _, text := range []string{`{"Zoë Quill":1,"zoe@example.com":2}`, `{"a":"Zoë Quill"`} {
		if got, ok := maskWork(text, true, ids, false); ok || got != text {
			t.Errorf("%s: %q %v, want it kept", text, got, ok)
		}
	}
}

type fakeRecords struct {
	left   map[string]int
	copies int
	named  string
	scope  PersonScope
	closed []string
	tasks  []string
	fails  error
}

func (f *fakeRecords) PersonScope(context.Context, string) (PersonScope, error) { return f.scope, nil }
func (f *fakeRecords) DeletePersonRows(_ context.Context, _ PersonScope, closed, _ []string) (map[string]int, error) {
	f.closed = closed
	return map[string]int{"api_keys": 1, "ui_sessions": 2, "link_codes": 0}, f.fails
}
func (f *fakeRecords) MaskTask(_ context.Context, id string, _ MaskFunc) (MaskedRecord, error) {
	f.tasks = append(f.tasks, id)
	switch id {
	case "runs":
		return MaskedRecord{Busy: true}, nil
	case "odd":
		return MaskedRecord{Rows: map[string]int{"tasks": 1}, Kept: []string{"executions"}}, nil
	}
	return MaskedRecord{Rows: map[string]int{"tasks": 1}}, nil
}
func (f *fakeRecords) MaskMission(context.Context, string, MaskFunc) (MaskedRecord, error) {
	return MaskedRecord{Busy: true}, nil
}
func (f *fakeRecords) MaskNamed(_ context.Context, mask MaskFunc) (MaskedRecord, error) {
	f.named, _ = mask("Zoë's phone, Zoë Quill", false)
	return MaskedRecord{Rows: map[string]int{"approver_devices": 1}}, nil
}
func (f *fakeRecords) MaskChatCopies(context.Context, PersonScope, MaskFunc) (MaskedRecord, error) {
	f.copies++
	return MaskedRecord{}, nil
}

func (f *fakeRecords) RunRowsLeft(context.Context) (map[string]int, error) { return f.left, nil }

type fakeAccess map[string]error

func (f fakeAccess) RemoveUserAccess(_ context.Context, id string) error { return f[id] }

func TestErasePersonRecords(t *testing.T) {
	store := &fakeRecords{}
	e := &Executor{Person: store, Access: fakeAccess{"last": persistence.ErrLastAdmin, "bad": errors.New("no database")}}
	res := &ErasureResult{AccountNames: []AccountNameOutcome{{AccountID: "gone", Replaced: true}, {AccountID: "last", Replaced: true},
		{AccountID: "bad", Replaced: true}, {AccountID: "in use"}}}
	e.erasePersonRecords(context.Background(), PersonScope{Tasks: []string{"done", "runs", "odd"}, Missions: []string{"m"}}, []string{"Zoë Quill"}, nil, res)

	if strings.Join(store.closed, " ") != "gone" {
		t.Errorf("rows deleted for the accounts %q; an account kept or in use loses none", store.closed)
	}
	if len(res.Failed) != 1 || res.Failed[0].RowID != "bad" {
		t.Errorf("failed: %+v", res.Failed)
	}
	var deferred []string
	for _, d := range res.Deferred {
		deferred = append(deferred, string(d.Table)+" "+d.RowID+": "+d.Reason)
	}
	for i, want := range []string{"users last: this is the only administrator", "missions m: this mission is active", "tasks runs: task runs, which this person started, has not ended",
		"tasks odd: a stored text could not be masked safely"} {
		if i >= len(deferred) || !strings.HasPrefix(deferred[i], want) {
			t.Errorf("deferral %d is not %q: %q", i, want, deferred)
		}
	}
	if res.Complete() {
		t.Error("the erasure is complete with work left")
	}
	want := []PersonRowsOutcome{{Table: "api_keys", Masked: 1}, {Table: "approver_devices", Masked: 1}, {Table: "tasks", Masked: 2}, {Table: "ui_sessions", Deleted: 2}}
	if !slices.Equal(res.PersonRows, want) {
		t.Errorf("counted %+v, want %+v", res.PersonRows, want)
	}
}

// Without an identifier there is nothing to mask by: the rows of the person go,
// and the records of work are left and said to be.
func TestErasePersonRecords_NoIdentifiers(t *testing.T) {
	store := &fakeRecords{}
	res := &ErasureResult{}
	(&Executor{Person: store}).erasePersonRecords(context.Background(), PersonScope{Tasks: []string{"done"}, Missions: []string{"m"}}, nil, nil, res)
	if len(store.tasks) != 0 || store.copies != 1 || len(res.Deferred) != 2 || res.Deferred[1].RowID != "done" || !strings.Contains(res.Deferred[1].Reason, "has NOT been changed") || len(res.PersonRows) != 2 {
		t.Errorf("tasks %v, result %+v", store.tasks, res)
	}
}

// GitHub #1450: rows of a run that retention had removed still held text, no path
// led to them, and the report said nothing.
func TestErasePersonRecords_RowsOfDeletedRuns_1450(t *testing.T) {
	res := &ErasureResult{}
	e := &Executor{Person: &fakeRecords{left: map[string]int{"execution_live_events": 12, "execution_hints": 0}}}
	e.erasePersonRecords(context.Background(), PersonScope{}, []string{"Zoë Quill"}, nil, res)
	if len(res.Deferred) != 1 || res.Deferred[0].Table != "execution_live_events" || !strings.HasPrefix(res.Deferred[0].Reason, "12 rows belong to runs") || res.Complete() {
		t.Errorf("complete %v, deferred %+v; want one entry that keeps the request open", res.Complete(), res.Deferred)
	}
}
