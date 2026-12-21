package service

// GitHub #800 (github-app-channel design, "Install-to-onboard"): the
// bindings an App-signed installation event writes, the one resolver that
// answers an App-backed project's App and installation, the reconciler that
// writes each bound repository's project into this node's config tree, and
// the routes the channel serves.

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/rs/zerolog"
	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/github"
	"vornik.io/vornik/internal/integrations"
	"vornik.io/vornik/internal/integrations/dialguard"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/secretstore"
	"vornik.io/vornik/internal/templates"
)

var (
	githubAppInstallEvents = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "vornik", Name: "github_app_install_events_total",
		Help: "Repositories in App installation events, by action and outcome (GitHub #800): bound, redelivery, claimed_elsewhere, stale, capped, removed.",
	}, []string{"action", "outcome"})
	githubAppRepositories = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "vornik", Name: "github_app_repositories",
		Help: "Repositories the registered GitHub Apps are bound to, by state (GitHub #800, #975): active, paused, held, removed, suspended, app_unregistered, app_pending.",
	}, []string{"state"})
	githubAppDeliveriesDropped = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "vornik", Name: "github_app_deliveries_dropped_total",
		Help: "Deliveries for a bound repository that were not routed, by why (GitHub #800).",
	}, []string{"state"})
	githubAppReconcile = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "vornik", Name: "github_app_reconcile_total",
		Help: "Reconciler passes over the App's listing on GitHub, by outcome (GitHub #973, #972): unchanged, listing_failed, no_account (an installation listed without its account), caught_up_added, caught_up_removed, caught_up_deleted.",
	}, []string{"outcome"})
)

// githubAppReviewTemplate is the template a bound repository's project is
// written from.
const githubAppReviewTemplate = "github-app-review"

// reconcileEvery is the reconciler's period: a node that missed an event,
// or was down for it, catches up within it.
const reconcileEvery = 5 * time.Minute

// githubAppBindings is the service side of the bindings.
type githubAppBindings struct {
	repo       persistence.GitHubAppBindingRepository
	configPath string
	configsDir string
	catalog    *templates.Catalog
	reg        *registry.Registry
	reload     func() error
	logger     zerolog.Logger
	// creds maps an App-backed project to its App, installation and
	// repository; the registry's resolver reads it.
	creds atomic.Pointer[map[string]boundCreds]
	// active is the routable rows, all every row, suspended the
	// installations' flags; refreshed with creds.
	active    atomic.Pointer[[]persistence.GitHubAppRepo]
	all       atomic.Pointer[[]persistence.GitHubAppRepo]
	suspended atomic.Pointer[map[int64]bool]
	kick      chan struct{}
	// list reads every registered App's installations and repositories on
	// GitHub (#973, #975): one entry per App, its error when that App's
	// listing failed. nil in tests that do not set one.
	list func(context.Context) []appListing
}

// appListing is one App's listing, or why it failed (GitHub #975). AppID is
// always the registration's id, also when err is set (listRegisteredApps
// sets it), so a failure is logged against its App.
type appListing struct {
	github.AppListing
	err error
}

// registeredApps is every registered App (id and key path set), read from
// the config file as it is now.
func registeredApps(configPath string) []config.GitHubAppRegistration {
	var out []config.GitHubAppRegistration
	for _, a := range integrations.ReadGitHubAppRegistrations(configPath) {
		if a.Registered() {
			out = append(out, a)
		}
	}
	return out
}

// appForRow is the registered App a binding routes and mints through
// (GitHub #975, item 4), or why it has none: "app_unregistered" when its App
// is not registered (a forgotten App); "app_pending" when it records no App
// yet (a row from before migration 268) and several Apps are registered, so
// the reconciler must say which; "" with no App registered at all. A binding
// with no App on an install with one App routes through that App, as before
// migration 268.
func appForRow(r persistence.GitHubAppRepo, apps []config.GitHubAppRegistration) (config.GitHubAppRegistration, string) {
	if len(apps) == 0 {
		return config.GitHubAppRegistration{}, "no_app"
	}
	if r.AppID == 0 {
		if len(apps) == 1 {
			return apps[0], ""
		}
		return config.GitHubAppRegistration{}, "app_pending"
	}
	for _, a := range apps {
		if a.AppID == r.AppID {
			return a, ""
		}
	}
	return config.GitHubAppRegistration{}, "app_unregistered"
}

func newGitHubAppBindings(repo persistence.GitHubAppBindingRepository, configPath, configsDir string, cat *templates.Catalog,
	reg *registry.Registry, reload func() error, logger zerolog.Logger) *githubAppBindings {
	b := &githubAppBindings{repo: repo, configPath: configPath, configsDir: configsDir, catalog: cat, reg: reg,
		reload: reload, logger: logger, kick: make(chan struct{}, 1)}
	empty := map[string]boundCreds{}
	b.creds.Store(&empty)
	return b
}

type boundCreds struct {
	registry.GitHubAppCreds
	repo string
	// rowApp is the binding's recorded App (0: none), so a lookup can check
	// the credentials against the registrations as they are now (#975).
	rowApp int64
}

// current reports whether c's App is still the App its binding routes
// through, read from the config file now (GitHub #975, review 3190 F1): a
// forgotten App, or a second App that makes a binding with no App pending,
// resolves nothing even before the next refresh.
func (b *githubAppBindings) current(c boundCreds) bool {
	app, why := appForRow(persistence.GitHubAppRepo{AppID: c.rowApp}, registeredApps(b.configPath))
	return why == "" && app.AppID == c.AppID
}

// InstallationFor is the one resolver: the App-backed project's App from
// the registration, its installation from its active, unsuspended row,
// and only when the block names that row's repository.
func (b *githubAppBindings) InstallationFor(projectID, repo string) (registry.GitHubAppCreds, bool) {
	c, ok := (*b.creds.Load())[projectID]
	if !ok || c.repo != persistence.NormaliseGitHubRepo(repo) || !b.current(c) {
		return registry.GitHubAppCreds{}, false
	}
	return c.GitHubAppCreds, true
}

// IssuesInstallationFor is the issues-only resolver (GitHub #976): a
// project no binding names gets the active, unsuspended binding of the
// repository it names. A paused or removed binding is not in the map, so
// pausing the repository stops every project on it. A project any binding
// names, in any state, gets nothing here: a paused review project must not
// fall through to its own repository's credentials by another door.
func (b *githubAppBindings) IssuesInstallationFor(projectID, repo string) (registry.GitHubAppCreds, bool) {
	want := persistence.NormaliseGitHubRepo(repo)
	if want == "" {
		return registry.GitHubAppCreds{}, false
	}
	for _, r := range *b.all.Load() {
		if r.ProjectID == projectID {
			return registry.GitHubAppCreds{}, false
		}
	}
	for _, c := range *b.creds.Load() {
		if c.repo == want {
			if !b.current(c) {
				return registry.GitHubAppCreds{}, false
			}
			return c.GitHubAppCreds, true
		}
	}
	return registry.GitHubAppCreds{}, false
}

// refresh reloads the routable rows and the resolver's map.
func (b *githubAppBindings) refresh(ctx context.Context) error {
	apps := registeredApps(b.configPath)
	rows, err := b.repo.ListGitHubAppRepos(ctx)
	if err != nil {
		return err
	}
	susp, err := b.repo.SuspendedGitHubAppInstallations(ctx)
	if err != nil {
		return err
	}
	m := map[string]boundCreds{}
	var active []persistence.GitHubAppRepo
	counts := map[string]int{}
	for _, r := range rows {
		state := r.State
		if state == persistence.GitHubAppRepoActive && susp[r.InstallationID] {
			state = "suspended"
		}
		app, why := appForRow(r, apps)
		switch {
		case state == persistence.GitHubAppRepoActive && why == "no_app":
			state = "app_unregistered" // no App is registered at all (review 3190 F3)
		case state == persistence.GitHubAppRepoActive && why != "":
			state = why
		}
		counts[state]++
		if why == "" && state == persistence.GitHubAppRepoActive {
			active = append(active, r)
			m[r.ProjectID] = boundCreds{GitHubAppCreds: registry.GitHubAppCreds{AppID: app.AppID, InstallationID: r.InstallationID,
				PrivateKeyPath: app.PrivateKeyPath, APIBaseURL: app.APIBaseURL}, repo: r.Repo, rowApp: r.AppID}
		}
	}
	for _, st := range []string{persistence.GitHubAppRepoActive, persistence.GitHubAppRepoPaused, persistence.GitHubAppRepoHeld,
		persistence.GitHubAppRepoRemoved, "suspended", "app_unregistered", "app_pending"} {
		githubAppRepositories.WithLabelValues(st).Set(float64(counts[st]))
	}
	b.creds.Store(&m)
	b.active.Store(&active)
	b.all.Store(&rows)
	b.suspended.Store(&susp)
	return nil
}

var projectIDCharRE = regexp.MustCompile(`[^a-z0-9]+`)

// projectIDFor fixes a repository's project id when its row is written, so
// every node derives the same one: gh-<owner>-<name>, cut to the template's
// 32 characters; when that names a project other than this repository's
// App-backed one, six hex digits of sha256(repo) are appended.
func projectIDFor(repo string, existing func(id string) *registry.Project) string {
	r := persistence.NormaliseGitHubRepo(repo)
	id := "gh-" + strings.Trim(projectIDCharRE.ReplaceAllString(r, "-"), "-")
	if len(id) > 32 {
		id = strings.TrimRight(id[:32], "-")
	}
	if p := existing(id); p == nil || isAppBackedFor(p, r) {
		return id
	}
	sum := sha256.Sum256([]byte(r))
	if len(id) > 25 {
		id = strings.TrimRight(id[:25], "-")
	}
	return id + "-" + hex.EncodeToString(sum[:])[:6]
}

func isAppBackedFor(p *registry.Project, repo string) bool {
	return p.Forge.GitHub.UseRegistration && persistence.NormaliseGitHubRepo(p.Forge.GitHub.Repo) == repo
}

// allowedListing is l with its installations judged by account (GitHub
// #972), as new maps: the caller's listing is not changed. An installation
// listed with no account is marked failed, so it is neither bound nor
// unbound; one whose account the App does not allow is dropped, so the
// reconciler treats it as no longer listed.
func allowedListing(l github.AppListing, apps []config.GitHubAppRegistration) github.AppListing {
	app, _ := eventApp(l.AppID, apps)
	out := l
	out.Installations = map[int64][]string{}
	out.Failed = map[int64]bool{}
	for inst, f := range l.Failed {
		out.Failed[inst] = f
	}
	for inst, repos := range l.Installations {
		account, named := l.Accounts[inst]
		switch {
		case !named:
			// Only this installation is skipped: the App-level listing is
			// still complete, so other installations' removals stand.
			out.Failed[inst] = true
			githubAppReconcile.WithLabelValues("no_account").Inc() // review d8a4 F3
		case app.AccountAllowed(account):
			out.Installations[inst] = repos
		}
	}
	return out
}

// eventApp is the registered App an installation event belongs to: its
// verified App, or the only registered App for an event with none.
func eventApp(appID int64, apps []config.GitHubAppRegistration) (config.GitHubAppRegistration, bool) {
	for _, a := range apps {
		if a.AppID == appID || (appID == 0 && len(apps) == 1) {
			return a, true
		}
	}
	return config.GitHubAppRegistration{}, false
}

// refusedAccount reports, logs and counts an event that would bind or resume
// an account its App does not allow (GitHub #972): created, added and
// unsuspend from an unlisted or missing account, or of an App not registered.
// Removals, deletions and suspensions always apply: they only reduce what is
// bound.
func (b *githubAppBindings) refusedAccount(ev github.InstallationEvent) bool {
	switch ev.Action {
	case "created", "added", "unsuspend":
	default:
		return false
	}
	app, ok := eventApp(ev.AppID, registeredApps(b.configPath))
	if ok && app.AccountAllowed(ev.Account) {
		return false
	}
	b.logger.Warn().Int64("app_id", ev.AppID).Str("account", ev.Account).Int64("installation_id", ev.InstallationID).
		Str("action", ev.Action).Msg("github app: an installation by an account the App does not allow binds nothing (allowed_accounts)")
	githubAppInstallEvents.WithLabelValues(ev.Action, "refused_account").Inc()
	return true
}

// onInstallationEvent stores a signed event (the channel's
// OnInstallationEvent), then refreshes and wakes the reconciler.
func (b *githubAppBindings) onInstallationEvent(ctx context.Context, ev github.InstallationEvent) error {
	if b.refusedAccount(ev) {
		return nil
	}
	pev := persistence.GitHubAppInstallationEvent{DeliveryID: ev.DeliveryID, AppID: ev.AppID, InstallationID: ev.InstallationID,
		Action: ev.Action, Removed: ev.Removed}
	// An id is taken when a row of another repository, an earlier
	// repository of this event, or a project that is not this repository's
	// review project holds it (review-20261118-a33a F1: widgets-go and
	// widgets.go derive one id).
	taken := map[string]string{} // id → repo
	if rows := b.all.Load(); rows != nil {
		for _, r := range *rows {
			taken[r.ProjectID] = r.Repo
		}
	}
	for _, repo := range ev.Added {
		norm := persistence.NormaliseGitHubRepo(repo)
		id := projectIDFor(repo, func(id string) *registry.Project {
			if other, ok := taken[id]; ok && other != norm {
				return &registry.Project{ID: id} // held by another repository
			}
			return b.reg.GetProject(id)
		})
		taken[id] = norm
		pev.Added = append(pev.Added, persistence.GitHubAppRepoAdd{Repo: repo, ProjectID: id})
	}
	res, err := b.repo.ApplyInstallationEvent(ctx, pev, time.Now().UTC())
	if err != nil {
		return err
	}
	for outcome, n := range res.Outcomes {
		githubAppInstallEvents.WithLabelValues(ev.Action, outcome).Add(float64(n))
	}
	b.logger.Info().Str("action", ev.Action).Int64("installation_id", ev.InstallationID).Bool("applied", res.Applied).
		Interface("outcomes", res.Outcomes).Msg("github app: installation event stored")
	if err := b.refresh(ctx); err != nil {
		b.logger.Warn().Err(err).Msg("github app: refreshing the bindings failed; the next pass retries")
	}
	b.wake()
	return nil
}

// wake runs the reconciler now (a pass already queued is enough).
func (b *githubAppBindings) wake() {
	select {
	case b.kick <- struct{}{}:
	default:
	}
}

// run is the reconciler: at start, on each event, and every five minutes.
func (b *githubAppBindings) run(ctx context.Context) {
	t := time.NewTicker(reconcileEvery)
	defer t.Stop()
	for {
		b.reconcileOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-b.kick:
		}
	}
}

// reconcileOnce writes the project of every active row this node's
// registry lacks, then reloads once.
func (b *githubAppBindings) reconcileOnce(ctx context.Context) {
	if err := b.refresh(ctx); err != nil {
		b.logger.Warn().Err(err).Msg("github app: reading the bindings failed")
		return
	}
	b.catchUp(ctx)
	if b.catalog == nil || b.configsDir == "" {
		return
	}
	m, ok := b.catalog.Get(githubAppReviewTemplate)
	if !ok {
		b.logger.Warn().Msg("github app: the github-app-review template is not installed; no project is written")
		return
	}
	wrote := false
	for _, row := range *b.active.Load() {
		if b.reg.GetProject(row.ProjectID) != nil {
			continue
		}
		if b.writeProject(m, row) {
			wrote = true
		}
	}
	if wrote && b.reload != nil {
		if err := b.reload(); err != nil {
			b.logger.Warn().Err(err).Msg("github app: reload after writing review projects failed")
		}
	}
}

// catchUpTimeout bounds one pass's listing of GitHub (review d0ef F6).
const catchUpTimeout = 4 * time.Minute

// catchUp applies, through the event path, the events a lost webhook would
// have (#973; the multi-App amendment, item 5): "added" for listed
// repositories with no binding; "removed" for repositories an installation
// no longer lists; "deleted" for an installation a complete App listing
// does not hold (#974: a forgotten App's bindings stop routing, their
// projects stay). It unbinds only from a complete, non-empty listing.
func (b *githubAppBindings) catchUp(ctx context.Context) {
	if b.list == nil {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, catchUpTimeout)
	listings := b.list(lctx)
	cancel()
	// #975: each App's listing is applied on its own; one App's failure
	// changes nothing of that App and stops no other.
	for _, l := range listings {
		b.catchUpApp(ctx, l)
	}
}

// catchUpApp applies one App's listing (catchUp's rules).
func (b *githubAppBindings) catchUpApp(ctx context.Context, la appListing) {
	l, err := la.AppListing, la.err
	if err != nil {
		githubAppReconcile.WithLabelValues("listing_failed").Inc()
		b.logger.Warn().Err(err).Int64("app_id", l.AppID).Msg("github app: listing an App's installations failed; nothing of that App is changed")
		return
	}
	if !l.Complete {
		githubAppReconcile.WithLabelValues("listing_failed").Inc()
		b.logger.Warn().Interface("failed_installations", l.Failed).Msg("github app: some installations could not be listed; their bindings are not unbound")
	}
	// #975: a listing judges only its own App's bindings and those with no
	// App yet (rows from before migration 268); another App's installations
	// are not in this listing and are not deleted by it.
	// #972: an installation the listing returns with no account changes
	// nothing (failing closed would unbind the whole App if the field went
	// missing); one whose account the App does not allow is treated as one
	// the App no longer lists.
	apps := registeredApps(b.configPath)
	if _, ok := eventApp(l.AppID, apps); !ok {
		// The listing's App is not registered now (forgotten meanwhile, or the
		// config could not be read): change nothing (review d8a4 F1). Its
		// bindings already route nothing (app_unregistered).
		b.logger.Warn().Int64("app_id", l.AppID).Msg("github app: the listed App is not registered now; nothing of it is changed")
		return
	}
	l = allowedListing(l, apps)
	byInst := map[int64]map[string]persistence.GitHubAppRepo{}
	for _, r := range *b.all.Load() {
		if r.AppID != 0 && l.AppID != 0 && r.AppID != l.AppID {
			continue
		}
		if l.Failed[r.InstallationID] {
			continue // listed with no account: neither bound nor unbound
		}
		if byInst[r.InstallationID] == nil {
			byInst[r.InstallationID] = map[string]persistence.GitHubAppRepo{}
		}
		byInst[r.InstallationID][r.Repo] = r
	}
	var events []github.InstallationEvent
	for inst, repos := range l.Installations {
		events = append(events, installationCatchUp(inst, repos, byInst[inst], l.Failed[inst])...)
	}
	if l.Complete {
		events = append(events, deletedInstallations(l, byInst)...)
	}
	stamp := time.Now().UTC().UnixNano()
	for _, ev := range events {
		ev.DeliveryID = fmt.Sprintf("reconcile-%d-%s-%d", ev.InstallationID, ev.Action, stamp)
		ev.AppID = l.AppID
		ev.Account = l.Accounts[ev.InstallationID]
		if err := b.onInstallationEvent(ctx, ev); err != nil {
			b.logger.Warn().Err(err).Str("action", ev.Action).Int64("installation_id", ev.InstallationID).Msg("github app: catching up failed")
			continue
		}
		githubAppReconcile.WithLabelValues("caught_up_" + ev.Action).Inc()
	}
	if len(events) == 0 {
		githubAppReconcile.WithLabelValues("unchanged").Inc()
	}
}

// installationCatchUp is one installation's events: "added" for listed
// repositories with no live binding; "removed" for bound repositories it no
// longer lists, only when its listing is complete and not empty. An empty
// answer for an installation the App lists is never read as "it lost every
// repository" (a pending permission or a restricted token can answer so);
// GitHub's own removed event does that (review d0ef F2).
func installationCatchUp(inst int64, repos []string, bound map[string]persistence.GitHubAppRepo, failed bool) []github.InstallationEvent {
	var events []github.InstallationEvent
	listed := map[string]bool{}
	var added []string
	for _, repo := range repos {
		norm := persistence.NormaliseGitHubRepo(repo)
		listed[norm] = true
		// #975: a live binding with no App (written before migration 268) is
		// sent again; the redelivery fills in the listing's App.
		if r, ok := bound[norm]; !ok || r.State == persistence.GitHubAppRepoRemoved || r.AppID == 0 {
			added = append(added, repo)
		}
	}
	if len(added) > 0 {
		events = append(events, github.InstallationEvent{InstallationID: inst, Action: "added", Added: added})
	}
	if failed || len(repos) == 0 {
		return events
	}
	var removed []string
	for repo, r := range bound {
		if !listed[repo] && r.State != persistence.GitHubAppRepoRemoved {
			removed = append(removed, repo)
		}
	}
	if len(removed) > 0 {
		sort.Strings(removed)
		events = append(events, github.InstallationEvent{InstallationID: inst, Action: "removed", Removed: removed})
	}
	return events
}

// deletedInstallations is a "deleted" for every installation with a live
// binding that a complete App listing does not hold (#974).
func deletedInstallations(l github.AppListing, byInst map[int64]map[string]persistence.GitHubAppRepo) []github.InstallationEvent {
	var events []github.InstallationEvent
	for inst, repos := range byInst {
		if _, ok := l.Installations[inst]; ok {
			continue
		}
		for _, r := range repos {
			if r.State != persistence.GitHubAppRepoRemoved {
				events = append(events, github.InstallationEvent{InstallationID: inst, Action: "deleted"})
				break
			}
		}
	}
	return events
}

// writeProject renders the row's project. An existing file is accepted
// only when it is this repository's App-backed project; otherwise nothing
// is written and the node does not route the repository.
func (b *githubAppBindings) writeProject(m templates.Manifest, row persistence.GitHubAppRepo) bool {
	rendered, err := b.catalog.MaterialiseFiles(m, map[string]string{"projectId": row.ProjectID, "displayName": row.Repo, "repo": row.Repo})
	if err != nil {
		b.logger.Warn().Err(err).Str("repo", row.Repo).Msg("github app: rendering the review project failed")
		return false
	}
	projectFile := filepath.Join(b.configsDir, "projects", row.ProjectID+".yaml")
	if raw, err := os.ReadFile(projectFile); err == nil {
		var p registry.Project
		if yaml.Unmarshal(raw, &p) != nil || !isAppBackedFor(&p, row.Repo) {
			b.logger.Warn().Str("repo", row.Repo).Str("project_id", row.ProjectID).
				Msg("github app: a project file of that id exists and is not this repository's review project; not overwritten, not routed on this node")
			return false
		}
		return false // it is ours; the next reload loads it
	}
	for target := range rendered {
		if _, err := os.Stat(filepath.Join(b.configsDir, target)); err == nil {
			delete(rendered, target) // another writer won the race; its file stands
		}
	}
	if _, err := templates.WriteRenderedFilesExclusive(b.configsDir, rendered); err != nil {
		b.logger.Warn().Err(err).Str("repo", row.Repo).Msg("github app: writing the review project failed")
		return false
	}
	b.logger.Info().Str("repo", row.Repo).Str("project_id", row.ProjectID).Msg("github app: review project written")
	return true
}

// routes is the channel's table for the active rows whose project this
// node has loaded.
func (b *githubAppBindings) routes(taskCreatorFor func(*registry.Project) github.TaskCreator) []github.RegisteredRoute {
	apps := registeredApps(b.configPath)
	if len(apps) == 0 {
		return nil
	}
	// Each App's key, read once per call; an App whose key cannot be read
	// or parsed routes none of its bindings (GitHub #975: the others still
	// route).
	keys := map[int64]*rsa.PrivateKey{}
	for _, a := range apps {
		raw, err := os.ReadFile(a.PrivateKeyPath)
		if err != nil {
			b.logger.Warn().Err(err).Int64("app_id", a.AppID).Msg("github app: an App's key cannot be read; its repositories are not routed")
			continue
		}
		key, err := github.LoadPrivateKeyPEM(raw)
		if err != nil {
			b.logger.Warn().Err(err).Int64("app_id", a.AppID).Msg("github app: an App's key does not parse; its repositories are not routed")
			continue
		}
		keys[a.AppID] = key
	}
	var out []github.RegisteredRoute
	susp := map[int64]bool{}
	if sp := b.suspended.Load(); sp != nil {
		susp = *sp
	}
	drop := func(row persistence.GitHubAppRepo, reason string) {
		// Bound but not routable: acked and counted, never handed to a
		// hand-made route.
		out = append(out, github.RegisteredRoute{Repo: row.Repo, DropReason: reason,
			InstallationConfig: github.InstallationConfig{InstallationID: row.InstallationID}})
	}
	if all := b.all.Load(); all != nil {
		for _, row := range *all {
			if row.State != persistence.GitHubAppRepoActive {
				drop(row, row.State)
				continue
			}
			if susp[row.InstallationID] {
				drop(row, "suspended")
				continue
			}
			if _, why := appForRow(row, apps); why != "" {
				drop(row, why)
			}
			// otherwise routed below, or not_provisioned
		}
	}
	for _, row := range *b.active.Load() {
		app, why := appForRow(row, apps)
		if why != "" {
			continue // dropped above; the registration changed since refresh
		}
		key, ok := keys[app.AppID]
		if !ok {
			drop(row, "app_key_unreadable")
			continue
		}
		p := b.reg.GetProject(row.ProjectID)
		if p == nil || !p.GitHubApp.UseRegistration {
			drop(row, "not_provisioned")
			continue
		}
		ic := github.InstallationConfig{ProjectID: p.ID, InstallationID: row.InstallationID, AppID: app.AppID, PrivateKey: key,
			RepoAllowlist: []string{row.Repo}, PRReviewLabels: p.GitHubApp.PRReviewLabels, MentionHandle: p.MentionHandle()}
		if taskCreatorFor != nil {
			ic.TaskCreator = taskCreatorFor(p)
		}
		out = append(out, github.RegisteredRoute{Repo: row.Repo, InstallationConfig: ic})
	}
	return out
}

// registeredChannelConfig is the channel config the registrations give: the
// first registered App whose secret resolves, its secret, and the App set
// (App id to webhook secret) of every registered App whose secret resolves
// (GitHub #975). false when no App is registered with a readable secret.
func registeredChannelConfig(configPath string) (config.GitHubAppRegistration, string, bool) {
	regn, secret, _, ok := registeredAppSet(configPath)
	return regn, secret, ok
}

func registeredAppSet(configPath string) (config.GitHubAppRegistration, string, map[int64]string, bool) {
	var first config.GitHubAppRegistration
	var firstSecret string
	set := map[int64]string{}
	for _, a := range integrations.ReadGitHubAppRegistrations(configPath) {
		if !a.Registered() {
			continue
		}
		s := secretstore.Value(a.WebhookSecretCredential)
		if s == "" {
			continue
		}
		if len(set) == 0 {
			first, firstSecret = a, s
		}
		set[a.AppID] = s
	}
	return first, firstSecret, set, len(set) > 0
}

// setupGitHubAppBindings builds the bindings and installs their resolver
// (GitHub #800). It returns the channel's registered options when an App is
// registered and its secret resolves; nil otherwise.
func (c *Container) setupGitHubAppBindings() *githubRegisteredOpts {
	if c.repos == nil || c.repos.GitHubAppBindings == nil || c.Registry == nil {
		return nil
	}
	configsDir := resolveRegistryConfigDir(c.ConfigPath)
	var cat *templates.Catalog
	if configsDir != "" {
		dir := filepath.Join(configsDir, "project-templates")
		if env := os.Getenv("VORNIK_TEMPLATES_DIR"); env != "" {
			dir = env
		}
		if loaded, err := templates.Load(dir); err == nil {
			loaded.SetDaemonFacts(c.templateDaemonFacts)
			cat = loaded
		} else {
			c.Logger.Warn().Err(err).Str("dir", dir).Msg("github app: template catalog load failed; review projects are not written")
		}
	}
	c.githubApps = newGitHubAppBindings(c.repos.GitHubAppBindings, c.ConfigPath, configsDir, cat, c.Registry,
		func() error {
			if c.ConfigReloader == nil {
				return nil
			}
			return c.ConfigReloader.Reload()
		}, c.Logger.With().Str("component", "github_app").Logger())
	c.githubApps.list = c.listRegisteredApps
	if err := c.githubApps.refresh(context.Background()); err != nil {
		c.Logger.Warn().Err(err).Msg("github app: reading the bindings at boot failed")
	}
	registry.SetGitHubAppResolver(c.githubApps.InstallationFor)
	registry.SetGitHubAppIssuesResolver(c.githubApps.IssuesInstallationFor)
	return c.githubRegisteredOpts()
}

func (c *Container) githubRegisteredOpts() *githubRegisteredOpts {
	regn, secret, apps, ok := registeredAppSet(c.ConfigPath)
	if !ok || c.githubApps == nil {
		return nil
	}
	return &githubRegisteredOpts{secret: secret, apiBase: regn.APIBaseURL, apps: apps, onEvent: c.githubApps.onInstallationEvent,
		onDrop: func(reason string) { githubAppDeliveriesDropped.WithLabelValues(reason).Inc() }}
}

// githubListTimeout bounds each listing request (§8: an explicit timeout).
const githubListTimeout = 30 * time.Second

// listRegisteredApps lists every registered App on GitHub for the reconciler
// (#973, #975). The registrations are read on every pass, so a re-registered
// or new App is listed with its own id and key; with none registered the
// pass lists nothing.
func (c *Container) listRegisteredApps(ctx context.Context) []appListing {
	var out []appListing
	for _, regn := range registeredApps(c.ConfigPath) {
		l, err := c.listRegisteredApp(ctx, regn)
		l.AppID = regn.AppID
		out = append(out, appListing{AppListing: l, err: err})
	}
	return out
}

// listRegisteredApp lists one registered App on GitHub.
func (c *Container) listRegisteredApp(ctx context.Context, regn config.GitHubAppRegistration) (github.AppListing, error) {
	pemBytes, err := os.ReadFile(regn.PrivateKeyPath)
	if err != nil {
		return github.AppListing{}, fmt.Errorf("read the App key: %w", err)
	}
	key, err := github.LoadPrivateKeyPEM(pemBytes)
	if err != nil {
		return github.AppListing{}, err
	}
	base := strings.TrimRight(regn.APIBaseURL, "/") // "" is api.github.com, as for the channel
	var hosts []string
	if c.Config != nil {
		hosts = c.Config.Integrations.AllowedHosts
	}
	client := dialguard.LoopbackURLGuard(base, hosts).HTTPClient(githubListTimeout)
	return github.ListAppInstallations(ctx, client, base, regn.AppID, key)
}

// registeredChannelKey identifies what a registered channel must be rebuilt
// for: the registered Apps' API base (GitHub #975: every App shares one; the
// channel's REST client dials it). Secrets and Apps swap through the App set
// without a rebuild. "" when nothing is registered.
func registeredChannelKey(regn config.GitHubAppRegistration, _ string, ok bool) string {
	if !ok {
		return ""
	}
	return "api:" + strings.TrimRight(regn.APIBaseURL, "/")
}

func (c *Container) githubChannelKey() string {
	if k := c.githubChannelKeyPtr.Load(); k != nil {
		return *k
	}
	return ""
}

func (c *Container) setGitHubChannelKey(k string) { c.githubChannelKeyPtr.Store(&k) }

// serveGitHubWebhook is the always-mounted route: the current channel, or
// a 404 while there is none, as the unmounted route answered before.
func (c *Container) serveGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	ch := c.githubChannel.Load()
	if ch == nil {
		http.NotFound(w, r)
		return
	}
	ch.HandleWebhook(w, r)
}

// applyGitHubHotConfig runs on every registry reload: it builds the
// registered channel when an App appeared after boot with no hand-made
// channel, and swaps the bound repositories' routes.
func (c *Container) applyGitHubHotConfig(reloader *config.ConfigReloader) {
	if c.githubApps == nil {
		return
	}
	if err := c.githubApps.refresh(context.Background()); err != nil {
		c.Logger.Warn().Err(err).Msg("hot-reload: github app bindings could not be read")
		return
	}
	ch := c.githubChannel.Load()
	// #975 (#973): every registered App's secret is in the channel's App set,
	// swapped here on every reload, so a new, re-registered or forgotten App
	// applies at once, also on a channel shared with hand-made projects. Only
	// a changed API base rebuilds the channel; with no App left a
	// registered-only channel stops being served.
	if ch != nil && ch.Registered() {
		_, _, apps, _ := registeredAppSet(c.ConfigPath)
		if c.githubChannelHandMade.Load() {
			set, collisions := unionAppSetsReporting(apps, ch.HandMadeApps())
			ch.SetAppSecrets(set)
			if len(collisions) > 0 && reloader != nil {
				reloader.RecordReloadWarning(fmt.Sprintf("github app: App %v is registered and also named by a hand-made github_app project; the registered App is served and the hand-made project's deliveries are refused; remove the project's block and restart", collisions))
			}
		} else {
			ch.SetAppSecrets(apps)
		}
	}
	if ch != nil && c.githubChannelHandMade.Load() && ch.Registered() {
		regn, secret, ok := registeredChannelConfig(c.ConfigPath)
		if ok && registeredChannelKey(regn, secret, ok) != c.githubChannelKey() && reloader != nil {
			reloader.RecordReloadWarning("github app: the registered Apps' API base changed while hand-made github_app projects share the channel; restart to serve it")
		}
	}
	if ch != nil && !c.githubChannelHandMade.Load() {
		regn, secret, ok := registeredChannelConfig(c.ConfigPath)
		if now := registeredChannelKey(regn, secret, ok); now != c.githubChannelKey() {
			c.Logger.Info().Int64("app_id", regn.AppID).Msg("github app: the registration changed; the channel is rebuilt")
			if !ok {
				c.githubChannel.Store(nil)
				c.setGitHubChannelKey("")
				return
			}
			ch = nil
		}
	}
	if ch == nil {
		opts := c.githubRegisteredOpts()
		if opts == nil {
			return
		}
		built, _, err := buildGitHubChannelRegistered(nil, c.githubTaskCreatorFor, c.Config.Integrations.AllowedHosts, c.Logger, opts)
		if err != nil || built == nil {
			msg := "github app: the registered App's channel could not be built; restart to retry"
			c.Logger.Warn().Err(err).Msg(msg)
			if reloader != nil {
				reloader.RecordReloadWarning(msg)
			}
			return
		}
		built.SetAIMarker(c.aiMarker())
		c.githubChannel.Store(built)
		c.GitHubChannel = built
		regn, secret, ok := registeredChannelConfig(c.ConfigPath)
		c.setGitHubChannelKey(registeredChannelKey(regn, secret, ok))
		ch = built
	}
	if !ch.Registered() {
		if _, _, ok := registeredChannelConfig(c.ConfigPath); ok && reloader != nil {
			reloader.RecordReloadWarning("github app: an App was registered while hand-made github_app projects run; restart to serve it beside them")
		}
		return
	}
	ch.SetRegisteredRoutes(c.githubApps.routes(c.githubTaskCreatorFor))
}
