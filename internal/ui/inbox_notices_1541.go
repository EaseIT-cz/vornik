package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// inboxNotices are the words for the codes that the inbox's decisions end
// with. Until GitHub #1541 no page showed them, and a card pressed in place
// answered with an empty 200: an approval that was refused, because the write
// had changed, had expired or somebody had decided already, looked exactly like
// one that went through. An unknown code shows nothing.
var inboxNotices = map[string]taskNotice{
	"web-write-approved":        {Text: "Approved. The form is sent now."},
	"web-write-rejected":        {Text: "Rejected. Nothing is sent."},
	"broker-action-approved":    {Text: "Approved. It is carried out now."},
	"broker-action-rejected":    {Text: "Rejected. Nothing is carried out."},
	"broker-actions-approved":   {Text: "Approved: %d. They are carried out now."},
	"broker-actions-rejected":   {Text: "Rejected: %d. Nothing of them is carried out."},
	"standing-grant-pause":      {Text: "The standing approval is paused. Each write asks you again."},
	"standing-grant-unpause":    {Text: "The standing approval works again."},
	"standing-grant-revoke":     {Text: "The standing approval is revoked. Each write asks you again."},
	"standing-grant-confirm":    {Text: "The standing approval is confirmed and works again."},
	"standing-grant-limit":      {Text: "Not approved: this project has as many standing approvals as it may have. Revoke one, or approve this write once.", Bad: true},
	"standing-grant-unchanged":  {Text: "Not changed: the standing approval is no longer in the state you saw. Reload the page.", Bad: true},
	"web-write-already-decided": {Text: "Not used: this was decided already. Your decision changed nothing.", Bad: true},

	"broker-action-not-approvable":  {Text: "Not approved: it changed after you saw it, it expired, or it was decided already. Reload the page and look again.", Bad: true},
	"broker-action-already-decided": {Text: "Not used: this was decided already. Your decision changed nothing.", Bad: true},
}

// inboxNotice is the banner for the inbox's query.
func inboxNotice(q url.Values) taskNotice {
	n := inboxNotices[q.Get("notice")]
	if strings.Contains(n.Text, "%d") {
		count, _ := strconv.Atoi(q.Get("n"))
		n.Text = fmt.Sprintf(n.Text, count)
	}
	return n
}

// tellHTMX has a page that posted in place show n as a toast: the element that
// the answer replaces cannot say it. Call it before the body is written.
func tellHTMX(w http.ResponseWriter, n taskNotice) {
	if n.Text == "" {
		return
	}
	b, err := json.Marshal(map[string]any{"vornikNotice": map[string]any{"text": n.Text, "bad": n.Bad}})
	if err == nil {
		w.Header().Set("HX-Trigger", string(b))
	}
}
