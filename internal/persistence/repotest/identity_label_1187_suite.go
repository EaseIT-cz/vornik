package repotest

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

var verified1187 = persistence.IdentityLabel{Display: "ada@acme.example", Email: "ada@acme.example", EmailVerified: true}

// labelled creates a user called name with one binding labelled display.
func (f *identityFixture) labelled(t *testing.T, name, display string) (userID, ext string) {
	t.Helper()
	u := &persistence.User{ID: uniqueID("user"), DisplayName: name, CreatedAt: clock()}
	wantOK(t, "CreateUser", f.identity.CreateUser(context.Background(), u))
	ext = uniqueID("ext")
	bound, err := f.identity.BindIdentity(context.Background(), &persistence.UserIdentity{ID: uniqueID("uident"), UserID: u.ID,
		Channel: "vornikcloud", ExternalID: ext, Display: display, CreatedAt: clock()})
	wantOK(t, "BindIdentity", err)
	if !bound {
		t.Fatal("fixture did not bind")
	}
	return u.ID, ext
}

func (f *identityFixture) refreshLabel(t *testing.T, ext string, l persistence.IdentityLabel) {
	t.Helper()
	wantOK(t, "RefreshIdentityLabel", f.identity.RefreshIdentityLabel(context.Background(), "vornikcloud", ext, l))
}

func (f *identityFixture) checkLabel(t *testing.T, userID, wantName string, want persistence.IdentityLabel) {
	t.Helper()
	v := f.view(t, userID)
	if v.DisplayName != wantName {
		t.Errorf("display name = %q, want %q", v.DisplayName, wantName)
	}
	if len(v.Identities) != 1 {
		t.Fatalf("identities = %+v, want one", v.Identities)
	}
	i := v.Identities[0]
	if got := (persistence.IdentityLabel{Display: i.Display, Email: i.Email, EmailVerified: i.EmailVerified}); got != want {
		t.Errorf("identity label = %+v, want %+v", got, want)
	}
}

// identityRefreshLabel pins RefreshIdentityLabel (GitHub #1187): an account
// created before the provider sent a name or an address kept showing an
// opaque id for good.
func identityRefreshLabel(t *testing.T, f *identityFixture) {
	t.Run("a_provider_name_follows_the_provider", func(t *testing.T) {
		id, ext := f.labelled(t, "sub-1", "sub-1")
		f.checkLabel(t, id, "sub-1", persistence.IdentityLabel{Display: "sub-1"})
		f.refreshLabel(t, ext, verified1187)
		f.checkLabel(t, id, verified1187.Display, verified1187)
		// Again, so the comparison is with the previous refresh; and an
		// address the provider no longer sends is cleared, not kept.
		f.refreshLabel(t, ext, persistence.IdentityLabel{Display: "Ada"})
		f.checkLabel(t, id, "Ada", persistence.IdentityLabel{Display: "Ada"})
	})
	t.Run("a_name_an_operator_set_stays", func(t *testing.T) {
		id, ext := f.labelled(t, "Ada from Sales", "sub-2")
		f.refreshLabel(t, ext, verified1187)
		f.checkLabel(t, id, "Ada from Sales", verified1187)
	})
	t.Run("another_account_with_the_same_label_is_untouched", func(t *testing.T) {
		_, ext := f.labelled(t, "Same Name", "Same Name")
		other, _ := f.labelled(t, "Same Name", "Same Name")
		f.refreshLabel(t, ext, verified1187)
		f.checkLabel(t, other, "Same Name", persistence.IdentityLabel{Display: "Same Name"})
	})
	identityRefreshLabelKeepsState(t, f)
}

// identityRefreshLabelKeepsState: a label is text, so nothing that decides
// access moves with it.
func identityRefreshLabelKeepsState(t *testing.T, f *identityFixture) {
	ctx := context.Background()
	t.Run("access_and_sessions_do_not_change", func(t *testing.T) {
		pending, ext := f.labelled(t, "sub-3", "sub-3")
		session := f.activeSession(t, pending)
		f.refreshLabel(t, ext, verified1187)
		if v := f.view(t, pending); v.Role != "" || v.Disabled || len(v.Projects) != 0 {
			t.Errorf("a pending account changed state: %+v", v)
		}
		if !f.sessionActive(t, session.TokenHash) {
			t.Error("the refresh revoked a session")
		}
		wantOK(t, "SetUserDisabled", f.identity.SetUserDisabled(ctx, pending, true))
		f.refreshLabel(t, ext, persistence.IdentityLabel{Display: "x"})
		if v := f.view(t, pending); !v.Disabled || v.Role != "" {
			t.Errorf("a disabled account changed state: %+v", v)
		}
	})
	t.Run("a_revoked_binding_is_not_found", func(t *testing.T) {
		id, ext := f.labelled(t, "sub-4", "sub-4")
		wantOK(t, "RevokeIdentity", f.identity.RevokeIdentity(ctx, "vornikcloud", ext))
		wantErr(t, "RefreshIdentityLabel(revoked)", f.identity.RefreshIdentityLabel(ctx, "vornikcloud", ext, verified1187), persistence.ErrIdentityNotFound)
		if v := f.view(t, id); v.DisplayName != "sub-4" {
			t.Errorf("a revoked binding renamed the account to %q", v.DisplayName)
		}
	})
	t.Run("a_new_binding_starts_without_an_address", func(t *testing.T) {
		id, ext := f.labelled(t, "sub-5", "sub-5")
		bare := persistence.IdentityLabel{Display: "again"}
		row := func(userID string) *persistence.UserIdentity {
			return &persistence.UserIdentity{ID: uniqueID("uident"), UserID: userID, Channel: "vornikcloud", ExternalID: ext, Display: "again", CreatedAt: clock()}
		}
		f.refreshLabel(t, ext, verified1187)
		if _, err := f.identity.BindIdentity(ctx, row(id)); err != nil {
			t.Fatal(err)
		}
		f.checkLabel(t, id, verified1187.Display, bare)
		f.refreshLabel(t, ext, verified1187)
		next := f.user(t)
		wantOK(t, "RebindIdentity", f.identity.RebindIdentity(ctx, row(next.ID)))
		f.checkLabel(t, next.ID, next.DisplayName, bare)
	})
}
