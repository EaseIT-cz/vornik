package datasubject

// GitHub #473 (GDPR design §4.24): the recipients a subject's rows reached,
// aggregated from the calls each reach path found.

import (
	"testing"
	"time"
)

func TestBuildReach473(t *testing.T) {
	d := func(day int) time.Time { return time.Date(2026, 11, day, 9, 0, 0, 0, time.UTC) }
	calls := []ReachCall{
		{Recipient: "bedrock:aws/eu-central-1", Via: ViaTask, At: d(3), Model: "m"},
		{Recipient: "bedrock:aws/eu-central-1", Via: ViaTask, At: d(1), Model: "m"},
		{Recipient: "bedrock:aws/eu-central-1", Via: ViaChatTurn, At: d(2), Model: "m"},
		{Recipient: "http:192.168.10.2", Via: ViaRetrievedChunk, At: d(4), Model: "q"},
		{Recipient: "local", Via: ViaTask, At: d(4), Model: "q"},
		{Recipient: "", Via: ViaTask, At: d(1), Model: "old-model"},
		{Recipient: "", Via: ViaTask, At: d(1), Model: "old-model"},
		{Recipient: "", Via: ViaTask, At: d(1), Model: "m", CacheHit: true},
	}
	r := BuildReach(calls)
	if len(r.ReceivedBy) != 3 {
		t.Fatalf("received_by %+v, want 3 (recipient x path)", r.ReceivedBy)
	}
	first := r.ReceivedBy[0]
	if first.Recipient != "bedrock:aws/eu-central-1" || first.Via != ViaChatTurn || first.Calls != 1 {
		t.Errorf("sorted first %+v", first)
	}
	task := r.ReceivedBy[1]
	if task.Via != ViaTask || task.Calls != 2 || task.First != "2026-11-01" || task.Last != "2026-11-03" {
		t.Errorf("task row %+v", task)
	}
	if p := r.ReceivedBy[2]; p.Note == "" {
		t.Errorf("a private address must carry the confirm note: %+v", p)
	}
	if r.LocalCalls != 1 {
		t.Errorf("local calls %d", r.LocalCalls)
	}
	if len(r.NotRecorded) != 1 || r.NotRecorded[0].Model != "old-model" || r.NotRecorded[0].Calls != 2 {
		t.Errorf("not recorded %+v (a cache hit is no call)", r.NotRecorded)
	}
	if len(r.Untraced) == 0 || r.Basis == "" {
		t.Errorf("untraced %v, basis %q", r.Untraced, r.Basis)
	}
}

func TestExport473_CarriesReachBesideTheConfiguredRecipients(t *testing.T) {
	e := &Export{}
	e.SetReach(BuildReach([]ReachCall{{Recipient: "http:gpu.example.net", Via: ViaTask, At: time.Now(), Model: "m"}}))
	if e.ReceivedBy == nil || len(e.ReceivedBy.ReceivedBy) != 1 {
		t.Fatalf("export reach %+v", e.ReceivedBy)
	}
}

// Code review ef7c F1: an IPv6 host holds colons, so the recipient's host is
// everything after the kind's colon, not after the last one.
func TestBuildReach473_MarksAPrivateIPv6Host(t *testing.T) {
	for _, r := range []string{"http:fe80::1", "http:fd12:3456::7", "http:10.0.0.5"} {
		got := BuildReach([]ReachCall{{Recipient: r, Via: ViaTask, At: time.Now(), Model: "m"}})
		if len(got.ReceivedBy) != 1 || got.ReceivedBy[0].Note == "" {
			t.Errorf("%s: want the private-address note, got %+v", r, got.ReceivedBy)
		}
	}
	if got := BuildReach([]ReachCall{{Recipient: "http:2001:db8::1", Via: ViaTask, At: time.Now(), Model: "m"}}); got.ReceivedBy[0].Note != "" {
		t.Errorf("a public IPv6 host carries no note: %+v", got.ReceivedBy)
	}
}
