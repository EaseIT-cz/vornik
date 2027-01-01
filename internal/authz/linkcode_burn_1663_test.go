package authz_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1663: the chat guard's call that cancels a pasted sign-in code was
// tested against a fake only, so nothing showed that the code is dead
// afterwards. This runs the real service on a real store.
func TestBurnExposedLinkCode_TheCodeCannotBeRedeemed_1663(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.File(t, "burn.db")
	identity, codes := sqlite.NewIdentityRepository(db.DB), sqlite.NewLinkCodeRepository(db.DB)
	accounts := authz.NewAccounts(identity, sqlite.NewAdminAuditRepository(db.DB)).WithLinkCodes(codes)
	user := &persistence.User{ID: "user_burn", DisplayName: "Burn", CreatedAt: time.Now().UTC()}
	if err := identity.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	issue := func() string {
		t.Helper()
		code, err := accounts.IssueLinkCode(ctx, user.ID, authz.Actor{Principal: "op", Source: "test"})
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	burn := func(code string) bool {
		t.Helper()
		burned, err := accounts.BurnExposedLinkCode(ctx, code)
		if err != nil {
			t.Fatal(err)
		}
		return burned
	}

	leaked, kept := issue(), issue()
	// As the chat guard passes it on: cut out of a person's sentence.
	_, found := authz.ScrubLinkCodes("here is my code " + strings.ToLower(leaked) + " thanks")
	if len(found) != 1 {
		t.Fatalf("the guard found %d codes in the message, want 1", len(found))
	}
	if !burn(found[0]) {
		t.Fatal("a live code was not cancelled")
	}
	if _, err := accounts.RedeemLinkCode(ctx, leaked, "telegram", "42", "someone"); !errors.Is(err, authz.ErrLinkCodeInvalid) {
		t.Fatalf("redeeming the leaked code: %v, want ErrLinkCodeInvalid", err)
	}
	if burn(leaked) || burn("LNK-AAAA-AAAA") {
		t.Error("a dead or unknown code counts as cancelled")
	}
	row, err := codes.GetLinkCode(ctx, codeHash(t, codes, user.ID, leaked, kept))
	if err != nil || row.UsedByChannel != "" {
		t.Fatalf("the other code was touched: %+v, %v", row, err)
	}
	if u, err := accounts.RedeemLinkCode(ctx, kept, "telegram", "42", "someone"); err != nil || u.ID != user.ID {
		t.Fatalf("the code that did not leak: %v, %v", u, err)
	}

	if burned, err := authz.NewAccounts(identity, nil).BurnExposedLinkCode(ctx, kept); burned || !errors.Is(err, authz.ErrLinkCodesUnavailable) {
		t.Errorf("without a store: %v, %v; want ErrLinkCodesUnavailable", burned, err)
	}
}

// codeHash is the stored hash of the one code still open.
func codeHash(t *testing.T, codes persistence.LinkCodeRepository, userID, leaked, kept string) string {
	t.Helper()
	open, err := codes.OutstandingLinkCodes(context.Background(), userID)
	if err != nil || len(open) != 1 {
		t.Fatalf("%d codes are open after one of two was cancelled, %v", len(open), err)
	}
	if id := authz.LinkCodeIDOf(open[0]); id != authz.LinkCodeID(kept) || id == authz.LinkCodeID(leaked) {
		t.Fatal("the wrong code was cancelled")
	}
	return open[0].CodeHash
}
