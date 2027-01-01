package ui

// Daemon-wide DB-backed API key inventory at /ui/admin/keys.
// Aggregates every project's keys into one operator view so
// the per-project-API-key migration's progress + rotation
// hygiene is visible without clicking through each project.
//
// Per-project /ui/projects/{id}/keys remains the editing
// surface; this page is read-only (no rotate / revoke /
// create) — admin actions land on the per-project page where
// they already exist + are tested. Its Connected apps section
// (GitHub #673 slice 4b2) follows the same rule: every grant is
// listed with a link to its project's page, where the revoke is.

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence"
)

// adminKeysFlash is every value of ?done= this page writes; a link's own words
// show nothing (GitHub #1735).
var adminKeysFlash = map[string]string{"error": "error", "caps-updated": "caps-updated"}

// AdminKeysData backs the /ui/admin/keys template.
type AdminKeysData struct {
	adminCommonData
	Available     bool
	Rows          []AdminKeyRow
	Counts        AdminKeysCounts
	FilterStatus  string
	FilterProject string
	StatusOptions []string
	Error         string
	Flash         string

	// The Connected apps section (GitHub #673 slice 4b2): the OAuth grants of
	// the live companion keys examined, how many keys were examined, whether
	// the cap stopped the walk, and how many keys could not be read, so "no
	// grants" is never "not looked".
	OAuthEnabled      bool
	OAuthGrants       []AdminOAuthGrant
	OAuthKeysExamined int
	OAuthCapped       bool
	OAuthKeysFailed   int
}

// AdminOAuthGrant is one grant with the project its key belongs to.
type AdminOAuthGrant struct {
	ProjectID string
	api.CompanionOAuthGrantRow
}

// adminOAuthKeyCap bounds the companion keys the Connected apps section
// examines: one indexed query each, inside the page's 5-second budget. A
// variable so a test can reach the cap.
var adminOAuthKeyCap = 500

// AdminKeysCounts summarises the row distribution so the header
// renders "12 active · 3 revoked · 1 expired" without summing
// the slice client-side.
type AdminKeysCounts struct {
	Total   int
	Active  int
	Revoked int
	Expired int
}

// AdminKeyRow is one key row — pre-formatted timestamps + status
// badge class. Same shape as the per-project /keys row so a future
// refactor could share the template partial.
type AdminKeyRow struct {
	ID             string
	ProjectID      string
	Name           string
	KeyPrefix      string
	Status         string // "active" / "revoked" / "expired"
	StatusBadge    string
	CreatedAt      string
	CreatedAgo     string
	LastUsedAt     string
	LastUsedAgo    string
	ExpiresAt      string
	RevokedAt      string
	CreatedBy      string
	RateLimitLabel string // "60 rps / 10 burst" or "unlimited"
	ClientKind     string // companion client kind (empty for non-companion keys)
	MemoryRead     bool
	MemoryWrite    bool
	SkillRead      bool
	SkillWrite     bool
	SkillAdmin     bool
}

// AdminKeys renders /ui/admin/keys. Filter axes: status,
// project. Defaults to status=active so the most common view
// (live keys) loads first.
func (s *Server) AdminKeys(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		s.adminKeySetCaps(w, r)
		return
	}
	q := r.URL.Query()
	// Default the status filter to active-only so the most common view (live
	// keys) loads first; an explicit status param (including the empty "all"
	// option) overrides this. q.Has distinguishes "param absent" (default to
	// active) from "?status=" (operator explicitly asked to show all).
	filterStatus := strings.TrimSpace(q.Get("status"))
	if !q.Has("status") {
		filterStatus = "active"
	}
	data := AdminKeysData{
		adminCommonData: adminCommonData{
			Title:       "API keys",
			CurrentPage: "admin-keys",
			IsAdmin:     true,
		},
		Available:     s.apiKeyRepo != nil && s.projectReg != nil,
		FilterStatus:  filterStatus,
		FilterProject: strings.TrimSpace(q.Get("project")),
		StatusOptions: []string{"", "active", "revoked", "expired"},
		Flash:         adminKeysFlash[q.Get("done")],
	}
	if !data.Available {
		s.render(w, "admin_keys.html", data)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	projects := s.projectReg.ListProjects()
	now := time.Now()
	var companionKeys []*persistence.APIKey
	for _, p := range projects {
		if p == nil {
			continue
		}
		if data.FilterProject != "" && p.ID != data.FilterProject {
			continue
		}
		rows, err := s.apiKeyRepo.ListByProject(ctx, p.ID)
		if err != nil {
			s.logger.Warn().Err(err).Str("project_id", p.ID).Msg("admin keys: list failed")
			data.Error = "Some projects failed to load: " + err.Error()
			continue
		}
		companionKeys = append(companionKeys, liveCompanionKeys(rows, now.UTC())...)
		for _, k := range rows {
			if k == nil {
				continue
			}
			row := adminKeyToRow(k, now)
			if data.FilterStatus != "" && row.Status != data.FilterStatus {
				continue
			}
			data.Rows = append(data.Rows, row)
			data.Counts.Total++
			switch row.Status {
			case "active":
				data.Counts.Active++
			case "revoked":
				data.Counts.Revoked++
			case "expired":
				data.Counts.Expired++
			}
		}
	}
	// Newest-first global order so recent rotations land at the top.
	sort.Slice(data.Rows, func(i, j int) bool {
		return data.Rows[i].CreatedAt > data.Rows[j].CreatedAt
	})
	if s.companionOAuthEnabled() {
		s.adminOAuthGrants(ctx, &data, companionKeys)
	}

	s.render(w, "admin_keys.html", data)
}

// adminKeySetCaps handles the per-key capability form POST: it grants
// or revokes the memory + skill flags via UpdateCapabilities. memory_write
// implies memory_read and skill_write implies skill_read (normalised here
// to match the API-layer gates). Redirects back with a flash.
func (s *Server) adminKeySetCaps(w http.ResponseWriter, r *http.Request) {
	if s.apiKeyRepo == nil {
		http.Error(w, "api-key repo not wired", http.StatusNotImplemented)
		return
	}
	_ = r.ParseForm()
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		http.Redirect(w, r, "/ui/admin/keys", http.StatusSeeOther)
		return
	}
	caps := persistence.APIKeyCapabilities{
		MemoryRead:  r.FormValue("memory_read") == "on",
		MemoryWrite: r.FormValue("memory_write") == "on",
		SkillRead:   r.FormValue("skill_read") == "on",
		SkillWrite:  r.FormValue("skill_write") == "on",
		SkillAdmin:  r.FormValue("skill_admin") == "on",
	}
	// Write implies read (mirror the API-layer gates + companion grant).
	if caps.MemoryWrite {
		caps.MemoryRead = true
	}
	if caps.SkillWrite {
		caps.SkillRead = true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.apiKeyRepo.UpdateCapabilities(ctx, id, caps); err != nil {
		http.Redirect(w, r, "/ui/admin/keys?done=error", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/ui/admin/keys?done=caps-updated", http.StatusSeeOther)
}

// adminKeyToRow converts the persistence row to the template-
// friendly shape. Pure — no I/O.
func adminKeyToRow(k *persistence.APIKey, now time.Time) AdminKeyRow {
	row := AdminKeyRow{
		ID:          k.ID,
		ProjectID:   k.ProjectID,
		Name:        k.Name,
		KeyPrefix:   k.KeyPrefix,
		CreatedAt:   k.CreatedAt.UTC().Format("2006-01-02 15:04:05 MST"),
		CreatedBy:   k.CreatedBy,
		ClientKind:  k.ClientKind,
		MemoryRead:  k.MemoryRead,
		MemoryWrite: k.MemoryWrite,
		SkillRead:   k.SkillRead,
		SkillWrite:  k.SkillWrite,
		SkillAdmin:  k.SkillAdmin,
	}
	row.CreatedAgo = humanDuration(now.Sub(k.CreatedAt)) + " ago"
	switch {
	case k.RevokedAt != nil:
		row.Status = "revoked"
		row.StatusBadge = "pill pill-danger"
		row.RevokedAt = k.RevokedAt.UTC().Format("2006-01-02 15:04:05 MST")
	case k.ExpiresAt != nil && k.ExpiresAt.Before(now):
		row.Status = "expired"
		row.StatusBadge = "pill pill-warn"
		row.ExpiresAt = k.ExpiresAt.UTC().Format("2006-01-02 15:04:05 MST")
	default:
		row.Status = "active"
		row.StatusBadge = "pill pill-ok"
		if k.ExpiresAt != nil {
			row.ExpiresAt = k.ExpiresAt.UTC().Format("2006-01-02 15:04:05 MST")
		}
	}
	if k.LastUsedAt != nil {
		row.LastUsedAt = k.LastUsedAt.UTC().Format("2006-01-02 15:04:05 MST")
		row.LastUsedAgo = humanDuration(now.Sub(*k.LastUsedAt)) + " ago"
	} else {
		row.LastUsedAgo = "never"
	}
	switch {
	case k.RateLimitRPS != nil && *k.RateLimitRPS > 0:
		burst := 0
		if k.RateLimitBurst != nil {
			burst = *k.RateLimitBurst
		}
		row.RateLimitLabel = formatRateLimit(*k.RateLimitRPS, burst)
	default:
		row.RateLimitLabel = "unlimited"
	}
	return row
}

// formatRateLimit returns "60 rps" or "60 rps / 10 burst".
// Kept here rather than in template_helpers so the admin-keys
// formatting stays close to its consumer.
func formatRateLimit(rps, burst int) string {
	if burst > 0 {
		return strItoa(rps) + " rps / " + strItoa(burst) + " burst"
	}
	return strItoa(rps) + " rps"
}

// strItoa is a one-line wrapper that exists so the template-
// adjacent code in this file doesn't pull strconv into its
// imports — keeps the surface tight.
func strItoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// adminOAuthGrants fills the Connected apps section from keys, in the order
// the page walked them (projects in registry order, keys as ListByProject
// returns them), at most adminOAuthKeyCap of them. Each key is queried on its
// own so one unreadable key is counted, not fatal.
func (s *Server) adminOAuthGrants(ctx context.Context, data *AdminKeysData, keys []*persistence.APIKey) {
	data.OAuthEnabled = true
	if len(keys) > adminOAuthKeyCap {
		keys, data.OAuthCapped = keys[:adminOAuthKeyCap], true
	}
	now := time.Now().UTC()
	for _, k := range keys {
		data.OAuthKeysExamined++
		rows, err := api.CompanionOAuthGrantRows(ctx, s.companionOAuth, append([]*persistence.APIKey(nil), k), now)
		if err != nil {
			data.OAuthKeysFailed++
			continue
		}
		for _, g := range rows {
			data.OAuthGrants = append(data.OAuthGrants, AdminOAuthGrant{ProjectID: k.ProjectID, CompanionOAuthGrantRow: g})
		}
	}
	sort.SliceStable(data.OAuthGrants, func(i, j int) bool {
		if data.OAuthGrants[i].ProjectID != data.OAuthGrants[j].ProjectID {
			return data.OAuthGrants[i].ProjectID < data.OAuthGrants[j].ProjectID
		}
		return data.OAuthGrants[i].KeyPrefix < data.OAuthGrants[j].KeyPrefix
	})
}
