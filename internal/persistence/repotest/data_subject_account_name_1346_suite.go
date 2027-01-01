package repotest

// GitHub #1346 (GDPR design, amendment 2026-12-25), found in review 2026-12-25:
// an erasure removed a person's sign-ins and left their name on the account row,
// and neither the access report nor the erasure report said so. Run on both
// drivers.

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

// AccountNameStore is the surface the account-name suite drives.
type AccountNameStore interface {
	DataSubjectStore
	datasubject.AccountAnonymiser
}

// QueryString reads one text value.
type QueryString func(ctx context.Context, query string, args ...any) (string, error)

type accountFixture struct {
	s    AccountNameStore
	exec Exec
	get  QueryString
}

const accountPersonName = "Anna Example"

func (f accountFixture) must(ctx context.Context, t *testing.T, q string, args ...any) {
	t.Helper()
	if err := f.exec(ctx, q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// account seeds an account with one sign-in per id in signIns.
func (f accountFixture) account(ctx context.Context, t *testing.T, signIns ...string) string {
	t.Helper()
	const at = "2026-12-01T09:00:00.000000000Z"
	id := uniqueID("usr")
	f.must(ctx, t, `INSERT INTO users (id, display_name, created_at) VALUES ($1, $2, $3)`, id, accountPersonName, at)
	for _, s := range signIns {
		f.must(ctx, t, `INSERT INTO user_identities (id, user_id, channel, external_id, display, created_at)
			VALUES ($1, $2, 'slack', $3, $4, $5)`, s, id, "ext-"+s, accountPersonName, at)
	}
	return id
}

func (f accountFixture) name(ctx context.Context, t *testing.T, account string) string {
	t.Helper()
	got, err := f.get(ctx, `SELECT display_name FROM users WHERE id = $1`, account)
	if err != nil {
		t.Fatalf("the account row must stay: %v", err)
	}
	return got
}

func (f accountFixture) link(ctx context.Context, t *testing.T, subj string, table datasubject.LinkableTable, row string) {
	t.Helper()
	if err := f.s.AddLink(ctx, subj, datasubject.Link{Table: table, RowID: row, Source: datasubject.SourceOperatorAsserted,
		Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.ExclusiveRow}); err != nil {
		t.Fatal(err)
	}
}

func (f accountFixture) items(ctx context.Context, t *testing.T, subj string) []datasubject.Item {
	t.Helper()
	items, err := f.s.CollectItems(ctx, subj, mustLinks(ctx, t, f.s, subj))
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func accountItem(items []datasubject.Item, account string) *datasubject.Item {
	i := slices.IndexFunc(items, func(it datasubject.Item) bool {
		return it.Table == datasubject.TableUsers && it.RowID == account
	})
	if i < 0 {
		return nil
	}
	return &items[i]
}

func (f accountFixture) plan(ctx context.Context, t *testing.T, subj string) *datasubject.ErasurePlan {
	t.Helper()
	plan, err := datasubject.PlanErasure(datasubject.Request{ID: uniqueID("dsr"), SubjectID: subj,
		Kind: datasubject.RequestErasure, State: datasubject.StateVerified, VerifiedAt: time.Now(),
		VerifiedBy: "op", ErasureGround: datasubject.GroundObjection}, f.items(ctx, t, subj), []string{"operator_asserted"})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func (f accountFixture) erase(ctx context.Context, t *testing.T, subj string) *datasubject.ErasureResult {
	t.Helper()
	res, err := (&datasubject.Executor{Rows: f.s, Artifacts: noArtifacts{}}).Execute(ctx, f.plan(ctx, t, subj))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Complete() {
		t.Fatalf("erasure incomplete: %+v %+v", res.Deferred, res.Failed)
	}
	return res
}

// RunDataSubjectAccountNameSuite pins what an erasure and an access report do
// with users.display_name.
func RunDataSubjectAccountNameSuite(t *testing.T, s AccountNameStore, exec Exec, get QueryString) {
	f := accountFixture{s: s, exec: exec, get: get}
	t.Run("last sign-in erased", func(t *testing.T) { accountLastSignIn(t, f) })
	t.Run("a sign-in is left", func(t *testing.T) { accountSignInLeft(t, f) })
	t.Run("a revoked sign-in does not keep the name", func(t *testing.T) { accountRevokedLeft(t, f) })
	t.Run("account without a sign-in", func(t *testing.T) { accountWithoutSignIn(t, f) })
	t.Run("account of two people", func(t *testing.T) { accountShared(t, f) })
	t.Run("the account row is never deleted", func(t *testing.T) {
		if err := f.s.DeleteRow(context.Background(), datasubject.TableUsers, "u"); err == nil {
			t.Fatal("an account must not be deleted as a plain row")
		}
	})
}

func accountLastSignIn(t *testing.T, f accountFixture) {
	ctx := context.Background()
	subj := mustSubject(ctx, t, f.s, "last")
	a, b := uniqueID("idn"), uniqueID("idn")
	account := f.account(ctx, t, a, b)
	bystander := f.account(ctx, t, uniqueID("idn"))
	f.link(ctx, t, subj, datasubject.TableUserIdentities, a)
	f.link(ctx, t, subj, datasubject.TableUserIdentities, b)

	it := accountItem(f.items(ctx, t, subj), account)
	if it == nil || it.Content != accountPersonName || it.Exclusivity != datasubject.ExclusiveRow ||
		!strings.Contains(it.Origin, "since 2026-12-01") {
		t.Fatalf("the access report must hold the account's name, got %+v", it)
	}

	plan := f.plan(ctx, t, subj)
	last := plan.Actions[len(plan.Actions)-1]
	if last.Table != datasubject.TableUsers || last.Disposition != datasubject.DispositionAnonymise ||
		!strings.Contains(last.Reason, "is replaced") {
		t.Fatalf("the plan must end with the account's name: %+v", plan.Actions)
	}
	if got := f.name(ctx, t, account); got != accountPersonName {
		t.Fatalf("planning (the dry run) changed the name to %q", got)
	}
	if n := len(mustLinks(ctx, t, f.s, subj)); n != 2 {
		t.Fatalf("planning (the dry run) changed the links: %d", n)
	}

	res := f.erase(ctx, t, subj)
	if got := f.name(ctx, t, account); got != datasubject.ErasedAccountName {
		t.Fatalf("after the last sign-in the account still reads %q", got)
	}
	if len(res.AccountNames) != 1 || !res.AccountNames[0].Replaced || res.RowsDeleted != 2 {
		t.Fatalf("result = %+v", res)
	}
	if got := f.name(ctx, t, bystander); got != accountPersonName {
		t.Fatalf("another account's name changed to %q", got)
	}
	// A run that stopped right after the sign-ins has replaced the name too:
	// the row delete does it in its own transaction.
	subj2, c := mustSubject(ctx, t, f.s, "stopped"), uniqueID("idn")
	account2 := f.account(ctx, t, c)
	f.link(ctx, t, subj2, datasubject.TableUserIdentities, c)
	for range 2 { // a repeat is a no-op
		if err := f.s.DeleteRow(ctx, datasubject.TableUserIdentities, c); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.name(ctx, t, account2); got != datasubject.ErasedAccountName {
		t.Fatalf("the sign-in went without the name: %q", got)
	}
}

func accountSignInLeft(t *testing.T, f accountFixture) {
	ctx := context.Background()
	subj := mustSubject(ctx, t, f.s, "left")
	mine, other := uniqueID("idn"), uniqueID("idn")
	account := f.account(ctx, t, mine, other)
	f.link(ctx, t, subj, datasubject.TableUserIdentities, mine)

	plan := f.plan(ctx, t, subj)
	if r := plan.Actions[len(plan.Actions)-1].Reason; !strings.Contains(r, "KEPT: 1 sign-in") {
		t.Fatalf("the preview must say the name stays: %q", r)
	}
	res := f.erase(ctx, t, subj)
	if got := f.name(ctx, t, account); got != accountPersonName {
		t.Fatalf("a sign-in is left, yet the name became %q", got)
	}
	if len(res.AccountNames) != 1 || res.AccountNames[0].Replaced || res.AccountNames[0].SignInsLeft != 1 {
		t.Fatalf("account names = %+v", res.AccountNames)
	}
	n := res.Narrative(plan)
	if !strings.Contains(n.Summary, "was kept, because a way to sign in is left") {
		t.Fatalf("the report's summary hides the kept name: %q", n.Summary)
	}
}

func accountRevokedLeft(t *testing.T, f accountFixture) {
	ctx := context.Background()
	subj := mustSubject(ctx, t, f.s, "revoked")
	mine, old := uniqueID("idn"), uniqueID("idn")
	account := f.account(ctx, t, mine, old)
	f.must(ctx, t, `UPDATE user_identities SET revoked_at = $1 WHERE id = $2`, "2026-12-02T09:00:00.000000000Z", old)
	f.link(ctx, t, subj, datasubject.TableUserIdentities, mine)
	f.erase(ctx, t, subj)
	if got := f.name(ctx, t, account); got != datasubject.ErasedAccountName {
		t.Fatalf("no one can sign in, yet the account reads %q", got)
	}
}

// accountWithoutSignIn: a disabled account, or one erased before #1346.
func accountWithoutSignIn(t *testing.T, f accountFixture) {
	ctx := context.Background()
	byID, byLink := mustSubject(ctx, t, f.s, "by id"), mustSubject(ctx, t, f.s, "by link")
	a, b := f.account(ctx, t), f.account(ctx, t)
	f.must(ctx, t, `UPDATE users SET disabled_at = $1 WHERE id = $2`, "2026-12-02T09:00:00.000000000Z", a)
	if err := f.s.AddIdentifier(ctx, byID, datasubject.Identifier{Kind: datasubject.KindUserID, Value: a,
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
		t.Fatal(err)
	}
	f.link(ctx, t, byLink, datasubject.TableUsers, b)
	for subj, account := range map[string]string{byID: a, byLink: b} {
		if it := accountItem(f.items(ctx, t, subj), account); it == nil || it.Content != accountPersonName {
			t.Fatalf("access report misses the name: %+v", it)
		}
		res := f.erase(ctx, t, subj)
		if got := f.name(ctx, t, account); got != datasubject.ErasedAccountName || len(res.AccountNames) != 1 {
			t.Fatalf("name %q, outcome %+v", got, res.AccountNames)
		}
		if it := accountItem(f.items(ctx, t, subj), account); it != nil {
			t.Fatalf("an account without a name is still collected: %+v", it)
		}
		if n := len(mustLinks(ctx, t, f.s, subj)); n != 0 {
			t.Fatalf("%d link(s) to the erased name survive", n)
		}
	}
}

func accountShared(t *testing.T, f accountFixture) {
	ctx := context.Background()
	anna, bob := mustSubject(ctx, t, f.s, "anna"), mustSubject(ctx, t, f.s, "bob")
	a, b := uniqueID("idn"), uniqueID("idn")
	account := f.account(ctx, t, a, b)
	f.link(ctx, t, anna, datasubject.TableUserIdentities, a)
	f.link(ctx, t, bob, datasubject.TableUserIdentities, b)
	if it := accountItem(f.items(ctx, t, anna), account); it == nil || !it.Exclusivity.TreatAsShared() {
		t.Fatalf("an account with another subject's sign-in is shared (Art 15(4)): %+v", it)
	}
	f.erase(ctx, t, anna)
	if got := f.name(ctx, t, account); got != accountPersonName {
		t.Fatalf("Bob still signs in, yet the name became %q", got)
	}
	f.erase(ctx, t, bob)
	if got := f.name(ctx, t, account); got != datasubject.ErasedAccountName {
		t.Fatalf("no one is left, yet the account reads %q", got)
	}
}

// personNameColumn matches a column that can hold a person's name or e-mail
// address, by its own name.
var personNameColumn = regexp.MustCompile(`^(name|display|author|email|username)$|_(name|email)$`)

// CheckPersonNameColumnsDecided takes every "table.column" of a fully migrated
// database. A column that can hold a person's name is exported by a collector,
// or is in datasubject.NameColumnReasons. GitHub #1346: users.display_name was
// in no list, so nothing noticed that erasure left it. It does not find a name
// in free text or under another column name.
func CheckPersonNameColumnsDecided(t *testing.T, columns []string) {
	t.Helper()
	examined, exported, reasoned := 0, 0, 0
	for _, c := range columns {
		table, col, _ := strings.Cut(c, ".")
		if !personNameColumn.MatchString(col) {
			continue
		}
		examined++
		reason, listed := datasubject.NameColumnReasons[c]
		covered := slices.Contains(subjectstore.ExportedColumns(table), col)
		switch {
		case covered && listed:
			t.Errorf("%s is exported and also listed as an exception: drop the reason", c)
		case covered:
			exported++
		case len(reason) >= 15:
			reasoned++
		default:
			t.Errorf("%s can hold a person's name, but no access report reads it and datasubject.NameColumnReasons gives no reason", c)
		}
	}
	if examined < 10 {
		t.Fatalf("only %d name columns found among %d columns: the listing is broken", examined, len(columns))
	}
	if !slices.Contains(columns, "users.display_name") {
		t.Error("users.display_name is not among the columns examined")
	}
	t.Logf("columns: %d; can hold a name: %d; exported: %d; with a reason: %d", len(columns), examined, exported, reasoned)
}
