package datasubject

import (
	"context"
	"fmt"
	"strings"
)

// ProfileRow is an operator profile's two text columns, as loaded: notes, and
// structured in its stored text form (GitHub #990, GDPR design §4.28.7).
type ProfileRow struct {
	OperatorID string
	Notes      string
	Structured string
}

// ProfileRedactor loads and rewrites an operator profile for the masking
// redaction of a shared link (§4.28.7). ApplyProfile writes both columns in
// one statement guarded on the loaded rendering and reports whether it wrote:
// false means the row changed since it was loaded.
type ProfileRedactor interface {
	LoadProfile(ctx context.Context, operatorID string) (ProfileRow, error)
	ApplyProfile(ctx context.Context, prior ProfileRow, notes, structured string) (bool, error)
}

// profileRedactable reports whether a shared operator-profile row can be
// redacted: the profile store is wired.
func (e *Executor) profileRedactable(t LinkableTable) bool {
	return t == TableOperatorProfile && e != nil && e.Redact != nil && e.Redact.Profiles != nil
}

// applyProfileRedact masks the subject's identifiers in a shared operator
// profile (§4.28.7): notes as text, structured as JSON (keys and values), the
// clean-verify floor over both written texts, review, then the guarded write.
// A row that changed since it was loaded is deferred, never retried here.
func (e *Executor) applyProfileRedact(ctx context.Context, a Action, ids []string, res *ErasureResult) {
	d := e.Redact
	ids = liveIdentifiers(ids)
	if len(ids) == 0 {
		e.deferRedaction(a, res, "the subject has no usable identifiers recorded, so no masking "+
			"could be verified; this row has NOT been changed")
		return
	}
	row, err := d.Profiles.LoadProfile(ctx, a.RowID)
	if err != nil {
		res.Failed = append(res.Failed, FailedAction{Table: a.Table, RowID: a.RowID,
			Err: fmt.Sprintf("load operator profile: %v", err)})
		return
	}
	notes := maskText(row.Notes, ids)
	if notes != row.Notes {
		notes += maskSuffix
	}
	structured := row.Structured
	if strings.TrimSpace(structured) != "" {
		if structured, err = maskJSON(row.Structured, ids); err != nil {
			e.deferRedaction(a, res, "the structured column could not be masked safely (it is not valid "+
				"JSON, or two of its keys would mask to the same key); this row has NOT been changed")
			return
		}
	}
	// THE FLOOR: the written notes and the whole written structured text, keys
	// included (review 66b1 F6).
	if !profileTextClean(ids, notes) || !profileTextClean(ids, structured) {
		e.deferRedaction(a, res, "the masked profile did not verify clean (an identifier survives in a "+
			"form literal masking does not reach), so nothing was written; this row has NOT been changed")
		return
	}
	before := map[string]*string{"notes": &row.Notes, "structured": &row.Structured}
	after := map[string]*string{"notes": &notes, "structured": &structured}
	changed := notes != row.Notes || structured != row.Structured
	if changed && !e.reviewApproved(a, joinFields(before), joinFields(after), ids, TranscriptMaskModel, res) {
		return
	}
	if changed {
		wrote, err := d.Profiles.ApplyProfile(ctx, row, notes, structured)
		if err != nil {
			res.Failed = append(res.Failed, FailedAction{Table: a.Table, RowID: a.RowID,
				Err: fmt.Sprintf("write operator profile: %v", err)})
			return
		}
		if !wrote {
			e.deferRedaction(a, res, "the profile changed since it was loaded, so nothing was written; "+
				"re-run the erasure; this row has NOT been changed")
			return
		}
	}
	res.Redacted = append(res.Redacted, RedactedAction{
		Table: a.Table, RowID: a.RowID, BeforeHash: hashFields(before), AfterHash: hashFields(after),
		Model: TranscriptMaskModel, Kind: TranscriptMasked, Verified: true,
		ReviewBypassed: d.ApplyWithoutReview && changed,
	})
}

// profileTextClean is the floor for one written text. Empty text is clean:
// notes default to ” and VerifyRedaction refuses empty output (it guards a
// model rewrite), as verifyTurnWrite skips empty transcript fields.
func profileTextClean(ids []string, text string) bool {
	return strings.TrimSpace(text) == "" || VerifyRedaction(ids, text) == nil
}
