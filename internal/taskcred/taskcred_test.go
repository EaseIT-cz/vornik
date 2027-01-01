package taskcred

import (
	"context"
	"errors"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

type store map[string][]*persistence.TaskCredential

func (s store) Upsert(context.Context, *persistence.TaskCredential) error { return nil }
func (s store) ListByTaskLatestExecution(_ context.Context, id string) ([]*persistence.TaskCredential, error) {
	if id == "broken" {
		return nil, errors.New("store down")
	}
	return s[id], nil
}

type tree map[string][]*persistence.Task

func (t tree) GetChildren(_ context.Context, id string) ([]*persistence.Task, error) {
	return t[id], nil
}

func TestForTask(t *testing.T) {
	creds := store{"own": {{Value: "own"}}, "leaf": {{Value: "leaf"}}, "foreign": {{Value: "foreign"}}}
	child := func(id, project string) *persistence.Task { return &persistence.Task{ID: id, ProjectID: project} }
	tasks := tree{
		"own":    {child("leaf", "p")},
		"parent": {child("broken", "p"), child("foreign", "other"), child("middle", "p")},
		"middle": {child("parent", "p"), child("leaf", "p")}, // a cycle ends
	}
	for id, want := range map[string]string{"own": "own", "parent": "leaf", "none": ""} {
		got, err := ForTask(context.Background(), creds, tasks, child(id, "p"))
		value := ""
		for _, c := range got {
			value += c.Value
		}
		if value != want || (err != nil) != (id == "parent") {
			t.Errorf("%s: %q, %v; want %q", id, value, err, want)
		}
	}
	if got, err := ForTask(context.Background(), creds, nil, child("parent", "p")); len(got) != 0 || err != nil {
		t.Errorf("without a task store: %v, %v", got, err)
	}
}
