package ui

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1407: the Adoption, Spend and Keys pages showed every project member
// what each colleague's key did and spent. Found by a review; a person sees it
// on the page, so these tests read the pages over a real database.

func credentialUseServer1407(t *testing.T) *Server {
	t.Helper()
	ctx, now := context.Background(), time.Now().UTC()
	db := sqlitetest.Open(t, filepath.Join(t.TempDir(), "v.db"))
	people, keys := sqlite.NewIdentityRepository(db.DB), sqlite.NewAPIKeyRepository(db.DB)
	usage, tasks := sqlite.NewTaskLLMUsageRepository(db.DB), sqlite.NewTaskRepository(db.DB)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	key := func(id, name string, cost float64, created time.Time) {
		must(keys.Create(ctx, &persistence.APIKey{ID: id, ProjectID: "shared", Name: name, KeyHash: "h-" + id,
			KeyPrefix: "vk_" + id, ClientKind: "claude-code", CreatedAt: created}))
		must(usage.Record(ctx, &persistence.TaskLLMUsage{ID: "u-" + id, ProjectID: "shared", StepID: "s", Role: "r", Model: "m",
			Source: "agent", CostUSD: cost, APIKeyID: ptr1224(id), RecordedAt: now.Add(-time.Hour)}))
	}
	for _, u := range []string{"ada", "ben"} {
		must(people.CreateUser(ctx, &persistence.User{ID: "user_" + u, DisplayName: u, CreatedAt: now}))
		key("akey_"+u, u+"/laptop", map[string]float64{"ada": 0.01, "ben": 7}[u], now)
		_, err := people.BindIdentity(ctx, &persistence.UserIdentity{ID: "i-" + u, UserID: "user_" + u, Channel: "api_key", ExternalID: "akey_" + u, CreatedAt: now})
		must(err)
		wf := "wf"
		must(tasks.Create(ctx, &persistence.Task{ID: "task-" + u, ProjectID: "shared", WorkflowID: &wf, Status: persistence.TaskStatusCompleted,
			CreationSource: persistence.TaskCreationSourceUser, CreatedByActor: ptr1224("user:user_" + u), Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now, MaxAttempts: 3, Attempt: 1}))
	}
	// Ada's key is the smallest of more than the 20 both tables keep.
	for i := range 25 {
		key(fmt.Sprintf("akey_fill%02d", i), fmt.Sprintf("filler-%02d", i), 1, now.Add(-time.Hour))
	}
	return NewServer(WithTaskRepository(tasks), WithIdentityRepository(people), WithAPIKeyRepository(keys), WithLLMUsageRepository(usage))
}

func TestCredentialUse1407_AMemberSeesOnlyTheirOwnRows(t *testing.T) {
	srv := credentialUseServer1407(t)
	const note = "shown to administrators"
	for _, path := range []string{"/ui/insights/adoption?projectId=shared", "/ui/spend?project=shared&window=7d"} {
		body := page1224(t, srv, path, "user", "user_ada")
		if !strings.Contains(body, "ada/laptop") {
			t.Errorf("%s: a member does not see their own key", path)
		}
		for _, other := range []string{"ben/laptop", "akey_ben", "user_ben", "filler-"} {
			if strings.Contains(body, other) {
				t.Errorf("%s: a member sees %q of somebody else", path, other)
			}
		}
		if !strings.Contains(body, note) {
			t.Errorf("%s: the page does not say that rows are left out", path)
		}
		// The totals are the project's: 7 + 25 + 0.01.
		if !strings.Contains(body, "32.01") {
			t.Errorf("%s: a member does not see the project's total", path)
		}
		for _, role := range []string{"admin", "tenant_admin"} {
			body = page1224(t, srv, path, role, "user_ada")
			if !strings.Contains(body, "ben/laptop") || strings.Contains(body, note) {
				t.Errorf("%s: a %s does not see every row", path, role)
			}
		}
	}
	if body := page1224(t, srv, "/ui/insights/adoption?projectId=shared", "user", "user_ada"); !strings.Contains(body, "user:user_ada") {
		t.Error("a member does not see their own task row")
	}
	if body := page1224(t, srv, "/ui/insights/adoption?projectId=shared", "admin", "user_ada"); !strings.Contains(body, "user:user_ben") {
		t.Error("an administrator does not see the other person's task row")
	}
}

// A person with no key and no task of their own still gets the note and the
// totals, never an empty page that reads as "nobody uses it".
func TestCredentialUse1407_AMemberWithoutAKey(t *testing.T) {
	srv := credentialUseServer1407(t)
	for _, path := range []string{"/ui/insights/adoption?projectId=shared", "/ui/spend?project=shared&window=7d"} {
		body := page1224(t, srv, path, "user", "user_new")
		if strings.Contains(body, "/laptop") || !strings.Contains(body, "shown to administrators") || !strings.Contains(body, "32.01") {
			t.Errorf("%s: want the totals and the note, and no row", path)
		}
	}
}

// When the accounts cannot be read the page hides rows; it never shows more.
func TestCredentialUse1407_UnreadableAccountsHideRows(t *testing.T) {
	srv := credentialUseServer1407(t)
	srv.identityRepo = failingUsers1407{}
	body := page1224(t, srv, "/ui/spend?project=shared&window=7d", "user", "user_ada")
	if strings.Contains(body, "/laptop") || strings.Contains(body, "filler-") {
		t.Error("a failed read of the accounts showed a key's row")
	}
}

type failingUsers1407 struct{ persistence.IdentityRepository }

func (failingUsers1407) ListUsers(context.Context) ([]persistence.UserAdminView, error) {
	return nil, context.DeadlineExceeded
}

// keySpend1407 answers the figure the Keys page shows, per key.
type keySpend1407 struct {
	persistence.TaskLLMUsageRepository
}

func (keySpend1407) SumCostByAPIKey(_ context.Context, id string, _, _ time.Time) (float64, error) {
	return map[string]float64{"akey_ada": 0.01, "akey_ben": 7}[id], nil
}

func TestCredentialUse1407_KeysPageShowsOwnSpendOnly(t *testing.T) {
	srv := credentialUseServer1407(t)
	srv.llmUsageRepo = keySpend1407{}
	page := func(role string) string {
		req := sessionRequest1224("/ui/projects/shared/keys", role, "user_ada", "shared")
		code, body := get411(req.Context(), t, srv, "/ui/projects/shared/keys")
		if code != http.StatusOK {
			t.Fatalf("keys page as %s: %d", role, code)
		}
		return body
	}
	member := page("user")
	if !strings.Contains(member, "ben/laptop") || strings.Contains(member, "7.00 USD") {
		t.Error("a member must see the other key and not what it spent")
	}
	if !strings.Contains(member, "0.01 USD spent") {
		t.Error("a member does not see what their own key spent")
	}
	if !strings.Contains(page("admin"), "7.00 USD spent") {
		t.Error("an administrator does not see what a key spent")
	}
}
