package api

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

type fakeAbandoned struct {
	rows  []persistence.AbandonedPush
	total int
}

func (f fakeAbandoned) AbandonedPushes(context.Context, int) ([]persistence.AbandonedPush, int, error) {
	return f.rows, f.total, nil
}

// GitHub #1149: the doctor names abandoned pushes by task, action and the
// target's host only (a URL may carry a secret), with a way to recover.
func TestCheckCompanionPushAbandoned_1149(t *testing.T) {
	h := &DoctorHandlers{}
	if got := h.checkCompanionPushAbandoned(context.Background()); got.Status != "SKIPPED" {
		t.Fatalf("unwired: %+v", got)
	}
	h.SetAbandonedPushes(fakeAbandoned{})
	if got := h.checkCompanionPushAbandoned(context.Background()); got.Status != "OK" {
		t.Fatalf("none abandoned: %+v", got)
	}
	h.SetAbandonedPushes(fakeAbandoned{total: 3, rows: []persistence.AbandonedPush{
		{TaskID: "task_1", Name: "abandoned:COMPLETED", URL: "http://10.0.0.9:8080/hook?token=SECRET"},
		{TaskID: "task_2", ActionID: "act_1", Name: "abandoned:executed", URL: "https://hooks.example/x"},
	}})
	got := h.checkCompanionPushAbandoned(context.Background())
	if got.Status != "WARNING" || len(got.Items) != 2 {
		t.Fatalf("abandoned: %+v", got)
	}
	if got.Items[0] != "task task_1: COMPLETED not delivered to 10.0.0.9:8080" ||
		got.Items[1] != "action act_1 (task task_2): executed not delivered to hooks.example" {
		t.Fatalf("items: %q", got.Items)
	}
	all := got.Message + strings.Join(got.Items, " ")
	if strings.Contains(all, "SECRET") || strings.Contains(all, "/hook") {
		t.Fatal("the check must name the host only")
	}
	if !strings.Contains(got.Message, "3 pushes") || !strings.Contains(got.Message, "To recover") {
		t.Fatalf("message: %s", got.Message)
	}
}
