//go:build e2e_ui

package ui

import (
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
)

// The first minutes: a new installation, the key its installer printed, and a
// homepage that has nothing to show yet and says so.
func TestSignInFirstRun(t *testing.T) {
	w := testbed.Start(t, testbed.Options{Empty: true, Enterprise: testbed.HasEnterprise()})
	b := open(t, w, nil, desktop)
	b.expect(`^HTTP 401: `) // the question for the key
	b.key(w.AdminKey)
	b.visit("/ui/")
	if at := b.where(); !strings.HasPrefix(at, "/ui/login") {
		t.Fatalf("without a sign-in the homepage opened %s, want the sign-in page", at)
	}
	b.click(`a[href*="method=key"]`)
	b.reaches("/ui/")
	b.visit("/ui/projects")
	b.sees("No projects yet")
	b.clean("the first sign-in")

	if !testbed.HasEnterprise() {
		return // a Community person needs a project's key to sign in
	}
	// Somebody who may not set the installation up has a homepage all the same:
	// it once sent them to the setup page, which refused them.
	user := open(t, w, w.SignIn(t, testbed.Viewer, "not-made-yet"), phone)
	user.visit("/ui/")
	user.clean("the homepage of a person who is no administrator")
}

// Sign out ends the session at the daemon, not only in this window; and a
// session that ran out leads to the sign-in page and not to an error.
func TestSignInEnds(t *testing.T) {
	b := journey(t, testbed.Viewer, desktop)
	shop := "/ui/projects/" + testbed.Shop
	b.visit(shop)
	before := b.cookies()
	b.click(`form[action="/ui/logout"] button`)
	b.reaches("/ui/login")
	b.visit(shop)
	if at := b.where(); !strings.HasPrefix(at, "/ui/login") {
		t.Errorf("signed out, the shop's page opened %s", at)
	}
	if status, _ := b.w.Get(t, &testbed.Person{Cookies: before}, shop); status == 200 {
		t.Error("the session of before still works after signing out")
	}

	p := b.w.SignIn(t, testbed.Viewer, testbed.Shop)
	late := open(t, b.w, p, phone)
	late.visit(shop)
	late.sees("Bike shop")
	if _, err := b.w.DB(t).Exec("UPDATE ui_sessions SET expires_at = ? WHERE user_id = ?", time.Now().Add(-time.Hour).UTC(), p.AccountID); err != nil {
		t.Fatal(err)
	}
	late.visit(shop)
	if at := late.where(); !strings.HasPrefix(at, "/ui/login") {
		t.Errorf("with an expired session the shop's page opened %s", at)
	}
	late.clean("an expired session")
}
