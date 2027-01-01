package ui

import (
	"net/http"

	"vornik.io/vornik/internal/admin"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
)

// manageCard is one card of the Manage overview (ui-design-refresh-design.md
// §17.2 M1, #759): what a Manage page is for, and a link to it.
type manageCard struct {
	Key, Label, Purpose, Href string
}

// managePurpose is each Manage destination's one line, in plain words.
var managePurpose = map[string]string{
	"projects":     "Your assistants: what each does, its settings and its keys.",
	"missions":     "Long-running work: what each mission has done, what it does now, and what it needs from you.",
	"companion":    "Create a key for Claude Code, Codex or another assistant, and see the ones you made.",
	"integrations": "The channels and services your assistants can use.",
	"admin-keys":   "API keys and the credentials Vornik keeps for you.",
	"admin-agents": "The coding agents connected to this instance.",
	"admin-skills": "Know-how your assistants apply, and the drafts waiting for approval.",
	"approvers":    "Pair, revoke and remove the phones that approve sensitive actions.",
	"reminders":    "Reminders and recurring jobs you have scheduled.",
	"insights":     "What each tool costs against its budget.",
	"trading":      "The trading assistant's settings and positions.",
	"my-account":   "Your profile, linked chat accounts and sessions.",
}

// manageCards decides on the server which Manage cards the viewer sees
// (design §17.2 M1). It reads the Manage entries of the edition-filtered
// model the rail renders, with one capability predicate; that model is built in
// memory, so the overview costs no query. An admin (an admin key or session,
// or auth off) sees every card. The owner (tenant_admin) sees the non-admin
// cards, and each OwnerHref entry at that address. Everyone else sees the
// non-admin cards. A card is a view, not a gate: each destination keeps its
// own server gate.
func (s *Server) manageCards(r *http.Request, has func(capability string) bool) []manageCard {
	ctx := r.Context()
	isAdmin := admin.IsAdminFromContext(ctx) || !api.IsAuthEnabledFromContext(ctx)
	isOwner := api.SessionRoleFromContext(ctx) == auth.RoleTenantAdmin
	var cards []manageCard
	for _, a := range navModelFunc(has)() {
		if a.Key != "manage" {
			continue
		}
		for _, d := range a.Dests {
			if d.Key == "manage-overview" {
				continue
			}
			href := d.Href
			if !isAdmin {
				if isOwner && d.OwnerHref != "" {
					href = d.OwnerHref
				} else if d.AdminOnly {
					continue
				}
			}
			cards = append(cards, manageCard{Key: d.Key, Label: d.Label, Purpose: managePurpose[d.Key], Href: href})
		}
	}
	// GitHub #794: on a managed instance the owner (and an admin) changes the
	// model provider here; the page is not in the nav (it would need its own
	// icon and nav-design amendment), so the overview links it.
	if s.managedHosting && (isAdmin || isOwner) {
		cards = append(cards, manageCard{Key: "model-provider", Label: "Model provider", Purpose: "The model provider your assistants use, and its key.", Href: "/ui/model-provider"})
	}
	return cards
}

// ManageData backs manage.html.
type ManageData struct {
	Title, CurrentPage string
	Cards              []manageCard
}

// Manage serves /ui/manage, the Manage door's landing page.
func (s *Server) Manage(w http.ResponseWriter, r *http.Request) {
	s.serveManage(w, r, s.navCap)
}

// serveManage is Manage with the capability predicate given (a seam for tests;
// the rail uses the same predicate).
func (s *Server) serveManage(w http.ResponseWriter, r *http.Request, has func(capability string) bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.render(w, "manage.html", ManageData{Title: "Manage", CurrentPage: "manage-overview", Cards: s.manageCards(r, has)})
}
