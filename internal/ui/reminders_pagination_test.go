package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/admin"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence"
)

// pgFaithfulReminderRepo applies ReminderListFilter the way PostgreSQL
// does: Status, OperatorID, ProjectID, FireBefore/FireAfter (strict),
// NewestFirst order with id as tie-break, and the PageSize cap.
type pgFaithfulReminderRepo struct {
	persistence.ReminderRepository
	rows []*persistence.Reminder
}

func (r *pgFaithfulReminderRepo) List(_ context.Context, f persistence.ReminderListFilter) ([]*persistence.Reminder, error) {
	limit := f.PageSize
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	var out []*persistence.Reminder
	for _, rem := range r.rows {
		if f.Status != "" && rem.Status != f.Status {
			continue
		}
		if f.ProjectID != "" && rem.ProjectID != f.ProjectID {
			continue
		}
		if f.OperatorID != "" && rem.OperatorID != f.OperatorID {
			continue
		}
		if !f.FireBefore.IsZero() && !rem.FireAt.Before(f.FireBefore) {
			continue
		}
		if !f.FireAfter.IsZero() && !rem.FireAt.After(f.FireAfter) {
			continue
		}
		cp := *rem
		out = append(out, &cp)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].FireAt.Equal(out[j].FireAt) {
			if f.NewestFirst {
				return out[i].FireAt.After(out[j].FireAt)
			}
			return out[i].FireAt.Before(out[j].FireAt)
		}
		if f.NewestFirst {
			return out[i].ID > out[j].ID
		}
		return out[i].ID < out[j].ID
	})
	if f.Offset > 0 {
		if f.Offset >= len(out) {
			return nil, nil
		}
		out = out[f.Offset:]
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func pgRow(id, project, operator, status string, fireAt time.Time) *persistence.Reminder {
	return &persistence.Reminder{
		ID: id, OperatorID: operator, Channel: "telegram", ChannelRef: "42",
		ProjectID: project, FireAt: fireAt, Content: "reminder-" + id,
		Status: persistence.ReminderStatus(status), CreatedAt: fireAt, CreatedVia: "test",
	}
}

// TestRemindersPagination_ScopedCallerWalksAllPages pins #1613: a caller
// scoped to two of three projects pages through a status view and gets
// exactly their reminders, once each, including rows sharing fire_at.
func TestRemindersPagination_ScopedCallerWalksAllPages(t *testing.T) {
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	var rows []*persistence.Reminder
	// 405 fired reminders across three projects, in time groups of 15
	// sharing one fire_at, interleaved so project ownership is mixed.
	for i := 0; i < 405; i++ {
		proj := []string{"proj-a", "proj-b", "proj-c"}[i%3]
		rows = append(rows, pgRow(fmt.Sprintf("r%03d", i), proj, "other-op",
			string(persistence.ReminderStatusFired), base.Add(time.Minute*time.Duration(i/15))))
	}
	// scopedUIRequest uses StaticAPIKeys; derive the principal the auth
	// middleware assigns to "scoped-key" instead of hardcoding its hash.
	get := func(page int) *http.Request {
		return scopedUIRequest(http.MethodGet,
			fmt.Sprintf("/reminders?status=fired&page=%d", page), []string{"proj-a", "proj-b"})
	}
	ownOperator := api.RequestOperatorID(get(1))
	if ownOperator == "" {
		t.Fatal("scopedUIRequest produced no operator principal")
	}
	// The scoped key's own global reminders, owned by that principal.
	rows = append(rows, pgRow("own00", "", ownOperator, string(persistence.ReminderStatusFired), base.Add(100*time.Minute)))
	for i := 1; i < 10; i++ {
		rows = append(rows, pgRow(fmt.Sprintf("own%02d", i), "", ownOperator,
			string(persistence.ReminderStatusFired), base.Add(time.Minute*time.Duration(100+i))))
	}
	repo := &pgFaithfulReminderRepo{rows: rows}
	srv := NewServer(WithReminderRepository(repo))
	counts := make(map[string]int)
	for page := 1; ; page++ {
		if page > 10 {
			t.Fatal("paging did not terminate")
		}
		rec := httptest.NewRecorder()
		srv.Reminders(rec, get(page))
		if rec.Code != http.StatusOK {
			t.Fatalf("page %d: status=%d body=%s", page, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		seenOnPage := make(map[string]bool)
		for _, m := range regexp.MustCompile(`reminder-(r\d{3}|own\d{2})`).FindAllStringSubmatch(body, -1) {
			if seenOnPage[m[1]] {
				continue // the row content renders twice: cell and title attribute
			}
			seenOnPage[m[1]] = true
			counts[m[1]]++
		}
		if !strings.Contains(body, `rel="next"`) {
			break
		}
	}
	if len(counts) != 280 {
		t.Fatalf("walk reached %d distinct rows, want 280 (270 from proj-a/proj-b + 10 own)", len(counts))
	}
	for id, n := range counts {
		if n != 1 {
			t.Fatalf("row %s seen %d times, want exactly once", id, n)
		}
		if id[0] == 'r' {
			n, _ := strconv.Atoi(id[1:])
			if n%3 == 2 {
				t.Fatalf("foreign project-c row %s leaked", id)
			}
		}
	}
}

// TestRemindersPagination_AdminGetsAllPages pins #1613 for admin.
func TestRemindersPagination_AdminGetsAllPages(t *testing.T) {
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	var rows []*persistence.Reminder
	for i := 0; i < 450; i++ {
		rows = append(rows, pgRow(fmt.Sprintf("r%03d", i), fmt.Sprintf("proj-%d", i%3),
			"other-op", string(persistence.ReminderStatusFired), base.Add(time.Minute*time.Duration(i))))
	}
	srv := NewServer(WithReminderRepository(&pgFaithfulReminderRepo{rows: rows}))
	get := func(page int) *http.Request {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/reminders?status=fired&page=%d", page), nil)
		ctx := api.ContextWithScopeForTesting(req.Context())
		ctx = admin.ContextWithAdmin(ctx, "session:admin")
		return req.WithContext(ctx)
	}
	counts := make(map[string]int)
	for page := 1; ; page++ {
		if page > 10 {
			t.Fatal("paging did not terminate")
		}
		rec := httptest.NewRecorder()
		srv.Reminders(rec, get(page))
		body := rec.Body.String()
		seenOnPage := make(map[string]bool)
		for _, m := range regexp.MustCompile(`reminder-(r\d{3})`).FindAllStringSubmatch(body, -1) {
			if seenOnPage[m[1]] {
				continue // the row content renders twice: cell and title attribute
			}
			seenOnPage[m[1]] = true
			counts[m[1]]++
		}
		if !strings.Contains(body, `rel="next"`) {
			break
		}
	}
	if len(counts) != 450 {
		t.Fatalf("admin walk reached %d distinct rows, want 450", len(counts))
	}
	for id, n := range counts {
		if n != 1 {
			t.Fatalf("admin walk saw row %s %d times, want exactly once", id, n)
		}
	}
}

// TestRemindersPagination_HugePageDoesNotPanic pins the F1 regression:
// an out-of-int64-range page must fall back to page 1, not wrap the
// slice start negative. Found at: handler (review of #1613).
func TestRemindersPagination_HugePageDoesNotPanic(t *testing.T) {
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	rows := []*persistence.Reminder{
		pgRow("huge-1", "proj-a", "other-op", string(persistence.ReminderStatusFired), base),
		pgRow("huge-2", "proj-a", "other-op", string(persistence.ReminderStatusFired), base.Add(time.Minute)),
	}
	srv := NewServer(WithReminderRepository(&pgFaithfulReminderRepo{rows: rows}))
	for _, target := range []string{
		"/reminders?status=fired&page=9223372036854775807",
		"/reminders?status=fired&page=999999999999999999999999",
		"/reminders?status=fired&page=-1",
		"/reminders?status=fired&page=abc",
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		ctx := api.ContextWithScopeForTesting(req.Context())
		ctx = admin.ContextWithAdmin(ctx, "session:admin")
		rec := httptest.NewRecorder()
		srv.Reminders(rec, req.WithContext(ctx))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", target, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "reminder-huge-2") {
			t.Fatalf("%s: expected fallback to page 1 (newest first), body=%s", target, rec.Body.String())
		}
	}
}

// TestRemindersPagination_NoStatusWalkHasNoRepeatsAcrossPageOne pins #1613
// requirement 1 for the no-status view: page 1 is pending soonest-first,
// and page 2 must continue the same sequence — not switch to a
// newest-first order that repeats pending rows already shown.
func TestRemindersPagination_NoStatusWalkHasNoRepeatsAcrossPageOne(t *testing.T) {
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	var rows []*persistence.Reminder
	for i := 0; i < 250; i++ {
		rows = append(rows, pgRow(fmt.Sprintf("p%03d", i), "proj-a", "other-op",
			string(persistence.ReminderStatusPending), base.Add(time.Minute*time.Duration(i))))
	}
	for i := 0; i < 250; i++ {
		rows = append(rows, pgRow(fmt.Sprintf("f%03d", i), "proj-a", "other-op",
			string(persistence.ReminderStatusFired), base.Add(-time.Minute*time.Duration(i+1))))
	}
	srv := NewServer(WithReminderRepository(&pgFaithfulReminderRepo{rows: rows}))
	get := func(page int) *http.Request {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/reminders?page=%d", page), nil)
		ctx := api.ContextWithScopeForTesting(req.Context())
		ctx = admin.ContextWithAdmin(ctx, "session:admin")
		return req.WithContext(ctx)
	}
	counts := make(map[string]int)
	var firstPage []string
	for page := 1; ; page++ {
		if page > 10 {
			t.Fatal("paging did not terminate")
		}
		rec := httptest.NewRecorder()
		srv.Reminders(rec, get(page))
		if rec.Code != http.StatusOK {
			t.Fatalf("page %d: status=%d body=%s", page, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		var pageIDs []string
		seenOnPage := make(map[string]bool)
		for _, m := range regexp.MustCompile(`reminder-((?:p|f)\d{3})`).FindAllStringSubmatch(body, -1) {
			if seenOnPage[m[1]] {
				continue // the row content renders twice: cell and title attribute
			}
			seenOnPage[m[1]] = true
			counts[m[1]]++
			pageIDs = append(pageIDs, m[1])
		}
		if page == 1 {
			firstPage = pageIDs
		}
		if !strings.Contains(body, `rel="next"`) {
			break
		}
	}
	if len(firstPage) != 200 {
		t.Fatalf("page 1 has %d rows, want 200", len(firstPage))
	}
	if firstPage[0] != "p000" || firstPage[199] != "p199" {
		t.Fatalf("page 1 not pending soonest-first: first=%s last=%s", firstPage[0], firstPage[199])
	}
	if len(counts) != 500 {
		t.Fatalf("walk reached %d distinct rows, want 500", len(counts))
	}
	for id, n := range counts {
		if n != 1 {
			t.Fatalf("row %s seen %d times, want exactly once", id, n)
		}
	}
}

// TestRemindersPagination_FirstPageNoStatusUnchanged pins #1613 point 3:
// with no status, page 1 is pending soonest-first, then newest, deduped.
func TestRemindersPagination_FirstPageNoStatusUnchanged(t *testing.T) {
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	rows := []*persistence.Reminder{
		pgRow("pend-late", "proj-a", "scoped-key", string(persistence.ReminderStatusPending), base.Add(3*time.Hour)),
		pgRow("pend-soon", "proj-a", "scoped-key", string(persistence.ReminderStatusPending), base.Add(time.Hour)),
		pgRow("pend-mid", "proj-a", "scoped-key", string(persistence.ReminderStatusPending), base.Add(2*time.Hour)),
		pgRow("fired-new", "proj-a", "scoped-key", string(persistence.ReminderStatusFired), base.Add(4*time.Hour)),
		pgRow("fired-old", "proj-a", "scoped-key", string(persistence.ReminderStatusFired), base.Add(-time.Hour)),
	}
	srv := NewServer(WithReminderRepository(&pgFaithfulReminderRepo{rows: rows}))
	req := scopedUIRequest(http.MethodGet, "/reminders", []string{"proj-a"})
	rec := httptest.NewRecorder()
	srv.Reminders(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	idx := func(id string) int { return strings.Index(body, "reminder-"+id) }
	if idx("pend-soon") < 0 || idx("pend-soon") > idx("pend-mid") || idx("pend-mid") > idx("pend-late") {
		t.Fatalf("pending not soonest-first: %s", body)
	}
	if idx("pend-late") > idx("fired-new") {
		t.Fatalf("newest-of-all should follow pending: %s", body)
	}
	if strings.Count(body, `/ui/reminders/pend-soon/`) != 3 { // pause, cancel, delete forms
		t.Fatalf("pending row duplicated in no-status page: %s", body)
	}
}

// countingReminderRepo counts the rows it hands out and can change the data
// before a read, or fail it. reads is 1 for the first List call.
type countingReminderRepo struct {
	pgFaithfulReminderRepo
	reads, rowsRead int
	before          func(read int) error
}

func (r *countingReminderRepo) List(ctx context.Context, f persistence.ReminderListFilter) ([]*persistence.Reminder, error) {
	r.reads++
	if r.before != nil {
		if err := r.before(r.reads); err != nil {
			return nil, err
		}
	}
	rows, err := r.pgFaithfulReminderRepo.List(ctx, f)
	r.rowsRead += len(rows)
	return rows, err
}

func firedRows(n int, project, operator string) []*persistence.Reminder {
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	rows := make([]*persistence.Reminder, 0, n)
	for i := range n {
		rows = append(rows, pgRow(fmt.Sprintf("r%04d", i), project, operator,
			string(persistence.ReminderStatusFired), base.Add(time.Minute*time.Duration(i))))
	}
	return rows
}

func adminRemindersBody(t *testing.T, repo persistence.ReminderRepository, target string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	ctx := admin.ContextWithAdmin(api.ContextWithScopeForTesting(req.Context()), "session:admin")
	rec := httptest.NewRecorder()
	NewServer(WithReminderRepository(repo)).Reminders(rec, req.WithContext(ctx))
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status=%d", target, rec.Code)
	}
	return rec.Body.String()
}

// Past reminders are never deleted. The first page of a long history must not
// read all of it: it would run into the page's time limit (review of #1613).
func TestReminders_FirstPageDoesNotReadTheWholeHistory(t *testing.T) {
	repo := &countingReminderRepo{pgFaithfulReminderRepo: pgFaithfulReminderRepo{rows: firedRows(3000, "proj-a", "other-op")}}
	body := adminRemindersBody(t, repo, "/reminders?status=fired")
	if !strings.Contains(body, "reminder-r2999") || !strings.Contains(body, `rel="next"`) {
		t.Fatal("page 1 must show the newest reminder and lead to page 2")
	}
	if repo.rowsRead > 2*remindersPageSize {
		t.Fatalf("page 1 read %d of 3000 rows, want at most %d", repo.rowsRead, 2*remindersPageSize)
	}
}

// A reminder that fires after the pending ones were read is fired in the
// second read. It is listed once.
func TestReminders_FiringBetweenTheReadsIsListedOnce(t *testing.T) {
	rem := pgRow("moving", "proj-a", "other-op", string(persistence.ReminderStatusPending), time.Now().Add(time.Minute))
	repo := &countingReminderRepo{pgFaithfulReminderRepo: pgFaithfulReminderRepo{rows: []*persistence.Reminder{rem}}}
	repo.before = func(read int) error {
		if read == 2 {
			rem.Status = persistence.ReminderStatusFired
		}
		return nil
	}
	body := adminRemindersBody(t, repo, "/reminders")
	if repo.reads != 2 {
		t.Fatalf("reads = %d, want 2: the test must cover the change between them", repo.reads)
	}
	if n := strings.Count(body, "/ui/reminders/moving/delete"); n != 1 {
		t.Fatalf("the reminder is listed %d times, want once", n)
	}
}

// When a later chunk cannot be read, the rows before it stay on the page and
// the page says that it is not complete.
func TestReminders_AFailedChunkKeepsTheRowsBeforeIt(t *testing.T) {
	repo := &countingReminderRepo{pgFaithfulReminderRepo: pgFaithfulReminderRepo{rows: firedRows(1200, "proj-a", "other-op")}}
	repo.before = func(read int) error {
		if read == 2 {
			return fmt.Errorf("connection lost")
		}
		return nil
	}
	// Page 3 needs 601 rows: two chunks of 500.
	body := adminRemindersBody(t, repo, "/reminders?status=fired&page=3")
	if !strings.Contains(body, "reminder-r0799") {
		t.Fatal("the rows of page 3 that were read are missing")
	}
	if !strings.Contains(body, "this list is not complete") {
		t.Fatal("the page must say that it is not complete")
	}
	// A failed read has no total, on the first page either.
	repo.reads = 0
	repo.before = func(int) error { return fmt.Errorf("connection lost") }
	if body := adminRemindersBody(t, repo, "/reminders?status=fired"); strings.Contains(body, "0 total") {
		t.Fatal("a failed read is shown as a total")
	}
}

// Rows a person may not see neither end the walk early nor show in a count.
func TestReminders_HiddenRowsDoNotCount(t *testing.T) {
	probe := scopedUIRequest(http.MethodGet, "/reminders", []string{"proj-a"})
	own := pgRow("mine", "", api.RequestOperatorID(probe), string(persistence.ReminderStatusFired),
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)) // older than all the others
	repo := &countingReminderRepo{pgFaithfulReminderRepo: pgFaithfulReminderRepo{rows: append(firedRows(900, "proj-b", "other-op"), own)}}
	for _, target := range []string{"/reminders", "/reminders?page=2", "/reminders?project=proj-b"} {
		rec := httptest.NewRecorder()
		NewServer(WithReminderRepository(repo)).Reminders(rec, scopedUIRequest(http.MethodGet, target, []string{"proj-a"}))
		body := rec.Body.String()
		if strings.Contains(body, "reminder-r") || strings.Contains(body, `rel="next"`) || strings.Contains(body, "there are more") {
			t.Fatalf("%s says something about reminders of proj-b", target)
		}
		if want := !strings.Contains(target, "project="); strings.Contains(body, "reminder-mine") != want {
			t.Fatalf("%s: the person's own reminder shown = %v, want %v", target, !want, want)
		}
	}
	// The time a read takes, and its failure, say something too.
	repo.reads = 0
	rec := httptest.NewRecorder()
	NewServer(WithReminderRepository(repo)).Reminders(rec, scopedUIRequest(http.MethodGet, "/reminders?project=proj-b", []string{"proj-a"}))
	if repo.reads != 0 {
		t.Fatalf("a project the person may not see was read %d times", repo.reads)
	}
}
