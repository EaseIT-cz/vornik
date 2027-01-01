package datasubject

import (
	"encoding/json"
	"strings"
	"testing"
)

// GitHub #1398: the access report printed the Telegram number of the person
// whose chat mentions the subject. Since #1416 the id of a web chat holds the
// account id of its person, and the report printed that too.
func TestExport1398_AnotherPersonsChatAddressIsNotShown(t *testing.T) {
	req := Request{ID: "r", SubjectID: "s", Kind: RequestAccess, State: StateVerified}
	items := []Item{
		{Table: TableChannelSessions, RowID: "telegram/555001", Exclusivity: SharedRow, Context: "channel_sessions record telegram/555001"},
		{Table: TableChannelSessions, RowID: "555002", Exclusivity: SharedRow, Context: "channel_sessions record 555002"},
		{Table: TableChannelSessions, RowID: "webchat/member@user_555003:abc", Exclusivity: SharedRow, Context: "channel_sessions record webchat/member@user_555003:abc"},
	}
	exp, err := BuildExport(req, items, nil)
	if err != nil {
		t.Fatal(err)
	}
	blob, _ := json.Marshal(exp)
	if s := string(blob); strings.Contains(s, "55500") || !strings.Contains(s, "telegram/(withheld)") || !strings.Contains(s, "webchat/(withheld)") {
		t.Errorf("report: %s", s)
	}
	exp.Items[0].Content = "leaked"
	if !exp.LeaksForeignContent(items) {
		t.Error("the check no longer sees content on a row whose id is withheld")
	}
}
