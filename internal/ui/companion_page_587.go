package ui

// The companion page (GitHub #587, #1212; operations-api-contract-design.md
// §7.2.3, §7.2.3a, §7.2.3c). Any signed-in console user connects their coding
// assistant, in a project they may use: the page shows the install steps, which carry no
// key, and its script calls the existing companion routes to create, list
// and revoke keys, under the console's session and CSRF rules. So the page
// mints nothing itself and its HTML never holds a key; the key exists only
// in the browser's memory, written with textContent, until the page is left.

import (
	"net/http"
	"net/url"
	"sort"
	"strings"

	"vornik.io/vornik/internal/admin"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
)

// companionProjectID is the project the Engineering template seeds (§7.2.1).
const companionProjectID = "companion"

// companionProjectOption is one project the page offers.
type companionProjectOption struct {
	ID       string
	Selected bool
}

// CompanionPageData backs companion.html.
type CompanionPageData struct {
	adminCommonData
	// HasProject: the session may use at least one project.
	HasProject bool
	// Projects are the projects the session may use, one preselected.
	Projects []companionProjectOption
	// IsAdmin: the how-to text for no project names vornikctl, not the operator.
	IsAdmin bool
	// Managed: with no project, a managed instance says the Engineering
	// template was not chosen.
	Managed bool
	// VornikURL is the instance's address the companion connects to.
	VornikURL string
	// VornikHost is its host name, for the AWS DevOps Agent form (#846).
	VornikHost string
}

// hostOf returns the host name of base, without scheme or port.
func hostOf(base string) string {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// companionPageProjects returns the projects r may use, sorted, with one
// preselected: companion (the managed template), else the first companion-*
// (a self-hosted companion project), else the first (§7.2.3c item 2). The
// rule is the API's: the page offers what the grant would allow.
func (s *Server) companionPageProjects(r *http.Request) []companionProjectOption {
	if s.projectReg == nil {
		return nil
	}
	var ids []string
	for _, p := range s.projectReg.ListProjects() {
		if p != nil && api.RequestAllowsProject(r, p.ID) {
			ids = append(ids, p.ID)
		}
	}
	sort.Strings(ids)
	pick := -1
	for i, id := range ids {
		if id == companionProjectID {
			pick = i
			break
		}
		if pick < 0 && strings.HasPrefix(id, companionProjectID+"-") {
			pick = i
		}
	}
	if pick < 0 && len(ids) > 0 {
		pick = 0
	}
	out := make([]companionProjectOption, len(ids))
	for i, id := range ids {
		out[i] = companionProjectOption{ID: id, Selected: i == pick}
	}
	return out
}

// CompanionPage serves GET /ui/companion to any request the console's
// authentication admits (§7.2.3c item 1). It mints nothing: its script
// calls the grant, list and revoke routes, each gated per project.
func (s *Server) CompanionPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "the companion page is read only", http.StatusMethodNotAllowed)
		return
	}
	base := s.webUIBaseURL
	if base == "" {
		base = "https://" + r.Host
	}
	projects := s.companionPageProjects(r)
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, "companion.html", CompanionPageData{
		adminCommonData: adminCommonData{Title: "Connect your companion", CurrentPage: "companion"},
		HasProject:      len(projects) > 0,
		Projects:        projects,
		// IsAdmin picks the no-project how-to text only; it gates nothing.
		// True when the admin gate marked the context (admin.IsAdminFromContext),
		// else when the session's role is admin, else when auth is off.
		IsAdmin: admin.IsAdminFromContext(r.Context()) || api.SessionRoleFromContext(r.Context()) == auth.RoleAdmin ||
			!api.IsAuthEnabledFromContext(r.Context()),
		Managed:    s.managedHosting,
		VornikURL:  strings.TrimRight(base, "/"),
		VornikHost: hostOf(base),
	})
}
