package datasubject

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// GitHub #472 (GDPR design §4.23 item 3): an exported item carries the date
// its row was linked to the subject beside the origin's own date, and none
// when the link's date is unknown.
func TestBuildExport472_LinkedOn(t *testing.T) {
	req := openRequest(RequestAccess, time.Now())
	if err := req.Verify("operator", "authenticated telegram session", time.Now()); err != nil {
		t.Fatal(err)
	}
	exp, err := BuildExport(req, []Item{
		{Table: TableChatAuditLog, RowID: "a", Exclusivity: ExclusiveRow, Content: "x", Origin: "o",
			LinkedOn: time.Date(2026, 11, 21, 23, 30, 0, 0, time.FixedZone("x", -2*3600))},
		{Table: TableChatAuditLog, RowID: "b", Exclusivity: ExclusiveRow, Content: "y", Origin: "o"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if exp.Items[0].LinkedOn != "2026-11-22" {
		t.Errorf("linked_on %q, want the UTC date 2026-11-22", exp.Items[0].LinkedOn)
	}
	b, _ := json.Marshal(exp.Items[1])
	if strings.Contains(string(b), "linked_on") {
		t.Errorf("an unknown link date must be omitted: %s", b)
	}
}
