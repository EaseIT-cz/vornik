package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"vornik.io/vornik/internal/datasubject"
)

// The --ground help is what an operator reads when they get the flag wrong, and
// it is the only place the discretion rule is stated at the point of decision.
// A ground missing from it is a ground nobody will pick.
func TestErasureGroundHelp_ListsEveryGroundWithItsArticle(t *testing.T) {
	help := erasureGroundHelp()
	for _, g := range []datasubject.ErasureGround{
		datasubject.GroundNoLongerNecessary,
		datasubject.GroundConsentWithdrawn,
		datasubject.GroundObjection,
		datasubject.GroundUnlawfulProcessing,
		datasubject.GroundLegalObligation,
		datasubject.GroundChildServices,
	} {
		if !strings.Contains(help, string(g)) {
			t.Errorf("help omits the ground value %q, so an operator cannot pass it", g)
		}
		if !strings.Contains(help, g.Article()) {
			t.Errorf("help omits %s for %q", g.Article(), g)
		}
	}
}

// The two discretion-removing grounds must be visibly flagged: choosing one
// destroys another person's data, and that consequence has to be on screen at the
// moment of choosing rather than discovered afterwards.
func TestErasureGroundHelp_FlagsTheDestructiveGrounds(t *testing.T) {
	for _, line := range strings.Split(erasureGroundHelp(), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		destructive := strings.Contains(line, string(datasubject.GroundUnlawfulProcessing)) ||
			strings.Contains(line, string(datasubject.GroundLegalObligation))
		flagged := strings.Contains(line, "deleted in full")
		if destructive && !flagged {
			t.Errorf("a discretion-removing ground must be flagged as destructive: %q", line)
		}
		if !destructive && flagged {
			t.Errorf("a discretionary ground must NOT be flagged as deleting in full: %q", line)
		}
	}
}

// The long help documents the ground→treatment mapping an operator relies on.
// If the letters here drift from the code, the operator picks the wrong limb.
func TestSubjectEraseHelp_MatchesTheCodeLettering(t *testing.T) {
	long := subjectEraseCmd.Long
	for _, g := range []datasubject.ErasureGround{
		datasubject.GroundUnlawfulProcessing,
		datasubject.GroundLegalObligation,
	} {
		if !strings.Contains(long, g.Article()) {
			t.Errorf("help text omits %s", g.Article())
		}
	}
	// And it must say plainly that redaction is not yet implemented, so nobody
	// reads a deferred row as an erased one.
	if !strings.Contains(strings.ToLower(long), "deferred") {
		t.Error("help must state that shared records are deferred, not erased, in this slice")
	}
}

type recordedAsOwn struct {
	ids   []datasubject.Identifier
	links []datasubject.Link
}

func (r *recordedAsOwn) AddIdentifier(_ context.Context, _ string, id datasubject.Identifier) error {
	r.ids = append(r.ids, id)
	return nil
}

func (r *recordedAsOwn) AddLinkIfAbsent(_ context.Context, _ string, l datasubject.Link) (bool, error) {
	r.links = append(r.links, l)
	return true, l.Validate()
}

// GitHub #1398: the first run deletes the sign-ins and rewrites the turns that
// say whose a web chat is. A second run must still know.
func TestRememberOwned_RecordsWhatIsThePersons(t *testing.T) {
	var got recordedAsOwn
	err := rememberOwned(context.Background(), &got, &datasubject.ErasurePlan{SubjectID: "s", Actions: []datasubject.Action{
		{Table: datasubject.TableChannelSessions, RowID: "webchat/member:mine", Exclusivity: datasubject.ExclusiveRow, ChatOwnership: datasubject.ChatOwnedBySubject},
		{Table: datasubject.TableChannelSessions, RowID: "webchat/member:theirs", Exclusivity: datasubject.SharedRow, ChatOwnership: datasubject.ChatOwnedByOther},
		{Table: datasubject.TableChannelSessions, RowID: "telegram/1", Exclusivity: datasubject.SharedRow},
		{Table: datasubject.TableChatAuditLog, RowID: "c1"},
		{Table: datasubject.TableOperatorProfile, RowID: "telegram:1", Exclusivity: datasubject.ExclusiveRow},
	}}, datasubject.PersonScope{Accounts: []string{"u1"}, Keys: []string{"k1"}, Speakers: []string{"telegram:1"}})
	var kinds []string
	for _, id := range got.ids {
		kinds = append(kinds, id.Kind+" "+id.Value)
	}
	if want := []string{"user_id u1", "api_key k1", "channel telegram:1", "channel 1", "web_chat member:mine"}; err != nil || !slices.Equal(kinds, want) {
		t.Fatalf("%q %v, want %q", kinds, err, want)
	}
	// Nothing else leads to these once the turns and sign-ins are gone (GitHub #1484).
	var rows []string
	for _, l := range got.links {
		rows = append(rows, l.RowID)
	}
	if want := []string{"webchat/member:mine", "webchat/member:theirs", "telegram/1", "telegram:1"}; !slices.Equal(rows, want) {
		t.Errorf("linked = %q, want %q", rows, want)
	}
}
