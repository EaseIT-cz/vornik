package datasubject

import (
	"net"
	"sort"
	"strings"
	"time"
)

// The recipients a subject's rows reached (GDPR data-subject rights design
// §4.24, GitHub #473; Art 19, Art 15(1)(c)). Export.Recipients (§4.22) lists
// who the configuration could send data to; Reach lists who received calls
// built from this subject's linked rows, from the per-call recipient.

// The paths by which a call can carry a linked row (§4.24 item 2).
const (
	ViaChatTurn       = "chat turn"
	ViaTask           = "task"
	ViaRetrievedChunk = "retrieved memory"
	ViaBackground     = "background processing in the project, an upper bound"
)

// ReachCall is one LLM call a reach path found.
type ReachCall struct {
	Recipient string
	Via       string
	At        time.Time
	Model     string
	CacheHit  bool
}

// ReceivedBy is one recipient reached by one path.
type ReceivedBy struct {
	Recipient string `json:"recipient"`
	Via       string `json:"via"`
	First     string `json:"first"`
	Last      string `json:"last"`
	Calls     int    `json:"calls"`
	Note      string `json:"note,omitempty"`
}

// NotRecorded counts calls with no recipient (made before #473), by model.
type NotRecorded struct {
	Model string `json:"model"`
	Calls int    `json:"calls"`
}

// Reach is the received_by section of a subject's reports.
type Reach struct {
	ReceivedBy  []ReceivedBy  `json:"received_by"`
	LocalCalls  int           `json:"local_calls"`
	NotRecorded []NotRecorded `json:"not_recorded"`
	Untraced    []string      `json:"untraced_tables"`
	Basis       string        `json:"basis"`
}

// reachUntraced are the linkable tables no call can be traced from.
var reachUntraced = []string{
	string(TableKnowledgeEntities), string(TableChannelSessions),
	string(TableOperatorProfile), string(TableUserIdentities), string(TableUsers),
}

const reachBasis = "Each listed recipient received at least one LLM call whose prompt could hold one of " +
	"the subject's linked rows: a chat turn itself, any call of a task holding a linked row, any call of " +
	"an execution that retrieved a linked memory, and any call in the project made outside a task. The " +
	"list is an upper bound, as routed when each call was recorded. A call recorded before version " +
	"2027.1.0 names the provider its model name routed to; a different one that served it can be missing. " +
	"A provider whose call failed is not listed, although it may have received the prompt: only the " +
	"provider that answered has a row. " +
	"Calls made before recipients were recorded are counted by model under not_recorded."

const privateNote = "private address: confirm whether a third party operates it"

// BuildReach aggregates calls by recipient and path. A cache hit reached no
// provider and is not counted; a "local" call is counted, not listed.
func BuildReach(calls []ReachCall) Reach {
	type key struct{ r, via string }
	agg := map[key]*ReceivedBy{}
	first, last := map[key]time.Time{}, map[key]time.Time{}
	notRec := map[string]int{}
	out := Reach{Untraced: append([]string(nil), reachUntraced...), Basis: reachBasis}
	for _, c := range calls {
		switch {
		case c.CacheHit:
			continue
		case c.Recipient == "local":
			out.LocalCalls++
			continue
		case c.Recipient == "":
			notRec[c.Model]++
			continue
		}
		k := key{c.Recipient, c.Via}
		rb := agg[k]
		if rb == nil {
			rb = &ReceivedBy{Recipient: c.Recipient, Via: c.Via}
			if privateRecipient(c.Recipient) {
				rb.Note = privateNote
			}
			agg[k] = rb
		}
		rb.Calls++
		if f, ok := first[k]; !ok || c.At.Before(f) {
			first[k] = c.At
		}
		if l, ok := last[k]; !ok || c.At.After(l) {
			last[k] = c.At
		}
	}
	for k, rb := range agg {
		rb.First, rb.Last = first[k].UTC().Format("2006-01-02"), last[k].UTC().Format("2006-01-02")
		out.ReceivedBy = append(out.ReceivedBy, *rb)
	}
	sort.Slice(out.ReceivedBy, func(i, j int) bool {
		a, b := out.ReceivedBy[i], out.ReceivedBy[j]
		if a.Recipient != b.Recipient {
			return a.Recipient < b.Recipient
		}
		return a.Via < b.Via
	})
	for m, n := range notRec {
		out.NotRecorded = append(out.NotRecorded, NotRecorded{Model: m, Calls: n})
	}
	sort.Slice(out.NotRecorded, func(i, j int) bool { return out.NotRecorded[i].Model < out.NotRecorded[j].Model })
	return out
}

// privateRecipient reports whether a "<kind>:<host>" recipient names a
// private address (RFC 1918, RFC 4193 or link-local).
func privateRecipient(r string) bool {
	// The kind holds no colon; an IPv6 host holds several (review ef7c F1).
	i := strings.Index(r, ":")
	if i < 0 {
		return false
	}
	ip := net.ParseIP(r[i+1:])
	return ip != nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// SetReach attaches the received_by section.
func (e *Export) SetReach(r Reach) { e.ReceivedBy = &r }
