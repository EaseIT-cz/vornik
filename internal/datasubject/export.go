package datasubject

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Item is one piece of data held about a subject, as collected from a linked
// row.
type Item struct {
	Table      LinkableTable
	RowID      string
	ProjectID  string
	Source     Source
	Confidence Confidence
	// Exclusivity decides whether Content may be emitted verbatim.
	Exclusivity Exclusivity
	// Content is the row's personal data as collected. For a shared row this is
	// NOT emitted; see Export.
	Content string
	// Context is a non-disclosing description (date, kind, origin) that can be
	// emitted even for a shared row, so the subject learns the item exists.
	Context string
	// Origin answers Art 14(2)(f) — where the data came from.
	Origin string
	// LinkedOn is when the row was tied to this subject (Link.CreatedAt).
	LinkedOn time.Time
	// ProvidedBySubject marks data the subject themselves provided under
	// consent or contract, which is the only data Art 20 portability covers.
	ProvidedBySubject bool
	// SignIns are the sign-ins (user_identities row ids, not revoked) that
	// still use an account. Set on TableUsers items only; the erasure plan
	// reads it to say whether the account's name goes (GitHub #1346).
	SignIns []string
	// ChatOwner is whose web chat a TableChannelSessions item is (GitHub #1398).
	ChatOwner ChatOwner
}

// ExportItem is one entry in the produced report.
type ExportItem struct {
	Table      string `json:"table"`
	RowID      string `json:"row_id"`
	ProjectID  string `json:"project_id,omitempty"`
	Source     string `json:"source"`
	Confidence string `json:"confidence"`
	Origin     string `json:"origin,omitempty"`
	// LinkedOn is the date the row was tied to this subject, beside the
	// origin's own date of when the data was obtained (§4.23).
	LinkedOn string `json:"linked_on,omitempty"`
	// Content is present only where it could be disclosed without affecting
	// another person's rights.
	Content string `json:"content,omitempty"`
	// Withheld is set when Content was suppressed, with the reason. A subject
	// is told the item EXISTS even when its content cannot be handed over.
	Withheld string `json:"withheld,omitempty"`
	Context  string `json:"context,omitempty"`
	InArt20  bool   `json:"portable"`
}

// ExportIdentifier is one identifier the deployment holds for the subject, as
// it appears in the report. Art 15(1) gives the subject the personal data
// itself, and the identifiers (an address, a channel id) are personal data; the
// source and confidence say how each was learned, as for every item.
type ExportIdentifier struct {
	Kind       string `json:"kind"`
	Value      string `json:"value"`
	Source     string `json:"source"`
	Confidence string `json:"confidence"`
}

// Export is the Art 15 / Art 20 report.
type Export struct {
	SubjectID string `json:"subject_id"`
	RequestID string `json:"request_id"`
	Kind      string `json:"kind"`
	// Identifiers lists what the deployment holds that identifies the
	// subject. Until 2026-10-21 this field was tagged json:"-": the CLI
	// filled it and the serialiser dropped it, so the report the subject
	// received omitted it (GDPR design §4.20, #115). Set it with
	// SetIdentifiers.
	Identifiers []ExportIdentifier `json:"identifiers"`
	Items       []ExportItem       `json:"items"`
	// MethodsRun names the binders that contributed, so the subject learns HOW
	// the search was performed rather than being handed a bare result.
	MethodsRun []string `json:"identification_methods"`
	// Limitations is the honest statement of what the search does not cover.
	Limitations []string `json:"limitations"`
	// RetainedCategories names data NOT produced or erased, with its ground.
	RetainedCategories map[string]string `json:"retained_categories,omitempty"`
	// Purposes, Recipients and Retention answer Art 15(1)(a), (c) and (d)
	// (GitHub #470, GDPR design §4.22). BuildExport fills the purposes from
	// the ROPA mirror and states recipients and retention as unknown; the
	// caller that has the configuration replaces them with SetRecipients and
	// SetRetention.
	Purposes   []ProcessingActivity `json:"purposes"`
	Recipients []Recipient          `json:"recipients"`
	Retention  RetentionStatement   `json:"retention"`
	// ReceivedBy is who received calls built from this subject's rows
	// (§4.24, #473), beside Recipients, who the configuration could send
	// data to. Set with SetReach.
	ReceivedBy *Reach `json:"received_by,omitempty"`
}

// SetIdentifiers records the subject's identifiers on the report, in the
// emitted shape. An empty set is emitted as an empty list, so "none held" is
// stated rather than absent.
func (e *Export) SetIdentifiers(ids []Identifier) {
	e.Identifiers = make([]ExportIdentifier, 0, len(ids))
	for _, id := range ids {
		e.Identifiers = append(e.Identifiers, ExportIdentifier{
			Kind: id.Kind, Value: id.Value, Source: string(id.Source), Confidence: string(id.Confidence),
		})
	}
}

// ErrNotVerified is returned when an export is attempted before the identity
// gate has been cleared.
var ErrNotVerified = fmt.Errorf("datasubject: request identity is not verified — " +
	"producing data for an unverified requester would itself be a personal-data breach (Art 12(6))")

// BuildExport assembles the report for a verified request.
//
// TWO PROPERTIES CARRY THIS FUNCTION, and both are the difference between a
// compliance feature and a breach:
//
//  1. The identity gate. An unverified request produces nothing at all. Handing
//     an Art 15 export to whoever asked is a disclosure of the subject's data to
//     a stranger, which makes the request mechanism an attack surface.
//
//  2. Art 15(4). A row that also concerns other people is NOT emitted verbatim.
//     The subject is told the item exists, with its date and origin, and the
//     content is withheld. Emitting a memory chunk naming three people because
//     one of them asked would trade one Art 15 obligation for two breaches.
//     `unknown` exclusivity is treated as shared, because guessing wrong in the
//     other direction discloses.
//
// Art 20 (portability) narrows the same collection to data the subject provided,
// because "export everything" would erase a distinction the article makes.
func BuildExport(req Request, items []Item, methodsRun []string) (*Export, error) {
	if !req.MayProduceData() {
		return nil, ErrNotVerified
	}
	if req.Kind != RequestAccess && req.Kind != RequestPortability {
		return nil, fmt.Errorf("datasubject: BuildExport handles access and portability, not %q", req.Kind)
	}
	portabilityOnly := req.Kind == RequestPortability

	out := &Export{
		SubjectID:          req.SubjectID,
		RequestID:          req.ID,
		Kind:               string(req.Kind),
		MethodsRun:         dedupeSorted(methodsRun),
		Purposes:           ropaPurposes(),
		Recipients:         append([]Recipient{noProviderRead}, StaticRecipients()...),
		Retention:          unknownRetention(),
		RetainedCategories: retainedCategories(),
	}

	for _, it := range items {
		if portabilityOnly && !it.ProvidedBySubject {
			continue
		}
		ei := ExportItem{
			Table: string(it.Table), RowID: it.RowID, ProjectID: it.ProjectID,
			Source: string(it.Source), Confidence: string(it.Confidence),
			Origin: it.Origin, Context: it.Context, InArt20: it.ProvidedBySubject,
		}
		if !it.LinkedOn.IsZero() {
			ei.LinkedOn = it.LinkedOn.UTC().Format("2006-01-02")
		}
		if it.Exclusivity.TreatAsShared() {
			ei.RowID = exportRowID(it)
			if ei.RowID != it.RowID {
				ei.Context = strings.ReplaceAll(ei.Context, it.RowID, ei.RowID)
			}
			ei.Withheld = sharedRecordNote
			if ei.Context == "" {
				// Never emit an item with neither content nor context — the
				// subject would learn nothing at all from the entry.
				ei.Context = fmt.Sprintf("a %s record", it.Table)
			}
		} else {
			ei.Content = it.Content
		}
		out.Items = append(out.Items, ei)
	}

	out.Limitations = limitationsFor(out.MethodsRun)
	return out, nil
}

// exportRowID is the row id a report may print. The id of a shared session is
// an address: a Telegram number, a mail thread, or a web chat's key, which holds
// an account id since #1416. It can be another person's, so only the channel is
// named (GitHub #1398).
func exportRowID(it Item) string {
	if it.Table != TableChannelSessions || !it.Exclusivity.TreatAsShared() {
		return it.RowID
	}
	kind, _, err := ParseChannelSessionRowID(it.RowID)
	if err != nil { // a bare id from before the kind was recorded
		return "(withheld)"
	}
	return kind + "/(withheld)"
}

// sharedRecordNote states the fact and who decides, not a legal determination:
// Art 15(4) needs an assessment, and the software makes none (GitHub #1407).
const sharedRecordNote = "This record also concerns other people. The software lists it and leaves its content out. " +
	"The operator decides whether you can get a copy with the other people's data removed, and tells you the reason if not."

// limitationsFor states what the search did NOT cover.
//
// This is in the artefact rather than a runbook because the data subject is the
// person entitled to know it. An export that reads as exhaustive when it is
// best-effort misleads precisely the person the right exists to protect.
func limitationsFor(methods []string) []string {
	lims := []string{
		"This report covers everything the deployment could IDENTIFY as being about you. " +
			"It is not a guarantee that no further data exists.",
		"Where you are named in free text, identification relies on automated entity " +
			"extraction, which misses references by pronoun, nickname, or indirect description.",
	}
	if !containsMethod(methods, string(SourceKGExtraction)) {
		lims = append(lims, "Free-text mention search did NOT run for this report, so records that "+
			"name you only in prose were not searched.")
	}
	lims = append(lims, "A record that also concerns other people is listed without its content. "+
		"The operator decides whether you can get a copy with the other people's data removed, and tells you the reason if not.",
		notInAccessReport())
	return lims
}

func containsMethod(methods []string, want string) bool {
	for _, m := range methods {
		if m == want {
			return true
		}
	}
	return false
}

// LeaksForeignContent reports whether any emitted item carries content from a
// row that is not exclusively about this subject.
//
// A self-check, meant to be asserted in tests and callable before a report is
// handed over: the Art 15(4) failure is silent, produces a plausible-looking
// export, and turns a compliance feature into a disclosure. Cheap to verify, so
// there is no reason to rely on the loop above being right by inspection.
func (e *Export) LeaksForeignContent(items []Item) bool {
	shared := map[string]bool{}
	for _, it := range items {
		if it.Exclusivity.TreatAsShared() {
			shared[string(it.Table)+"\x00"+it.RowID] = true
			shared[string(it.Table)+"\x00"+exportRowID(it)] = true
		}
	}
	for _, ei := range e.Items {
		if ei.Content != "" && shared[ei.Table+"\x00"+ei.RowID] {
			return true
		}
	}
	return false
}

func dedupeSorted(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
