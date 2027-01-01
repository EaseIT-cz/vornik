package repotest

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

// RunRawKeyActors1431 seeds the records that held API keys, as older versions
// wrote them (GitHub #1431), runs migrate twice and checks each value. ph
// renders the n-th placeholder.
func RunRawKeyActors1431(t *testing.T, db *sql.DB, ph func(int) string, trusts persistence.CompanionOIDCTrustRepository, keys persistence.APIKeyRepository, migrate func() error) {
	t.Helper()
	f := keyActors1431{t: t, db: db, prefix: uniqueID("m301") + "-", ph: strings.NewReplacer("$1", ph(1), "$2", ph(2))}
	t.Cleanup(f.clear)
	ts := trusts792{t: t, repo: trusts, keys: keys, ctx: context.Background(), now: time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)}

	for _, c := range keyActorCases1431 {
		for v := range c.rows {
			f.exec(c.insert, f.id(c.name, v), c.stored(v))
		}
	}
	// A payload that is no object, or absent, stays as it is.
	odd := map[string]any{"list": `["api-key:…wxyz"]`, "text": `"api-key:…wxyz"`, "none": nil}
	for name, state := range odd {
		f.exec(insertSignInPayload1431, f.prefix+name, state)
	}
	before := map[string]persistence.CompanionOIDCTrust{}
	repoID := time.Now().UnixNano()
	for v := range trustMakers1431 {
		repoID++
		tr := ts.trust(ts.key("proj-1431"), repoID, "push")
		tr.CreatedBy = v
		ts.create(tr)
		before[v] = ts.only(tr)
	}

	for range 2 { // idempotent
		if err := migrate(); err != nil {
			t.Fatal(err)
		}
	}

	examined := 0
	for _, c := range keyActorCases1431 {
		for v, want := range c.rows {
			examined++
			if got := f.read(c.read, f.id(c.name, v)); !c.same(got, want) {
				t.Errorf("%s: %q became %q, want %q", c.name, v, got, want)
			}
		}
	}
	for name, state := range odd {
		examined++
		if want, _ := state.(string); f.read(readSignInPayload1431, f.prefix+name) != want {
			t.Errorf("the migration changed a payload without an actor, %q", want)
		}
	}
	// only reads through the lookup a CI job signs in by: a trust an older
	// version wrote is found as before, and only the name of its maker differs.
	for v, want := range trustMakers1431 {
		examined++
		got := ts.only(before[v])
		if got.CreatedBy != want {
			t.Errorf("trust: %q became %q, want %q", v, got.CreatedBy, want)
		}
		if got.CreatedBy = v; !reflect.DeepEqual(got, before[v]) {
			t.Errorf("the migration changed a trust:\n%+v\nwas\n%+v", got, before[v])
		}
	}
	t.Logf("examined %d stored values in %d places", examined, len(keyActorCases1431)+1)
}

const (
	akey1431                = "akey_20260601000000_0011223344556677"
	insertSignInPayload1431 = `INSERT INTO admin_audit (id, ts, principal, source, action, after_state) VALUES ($1, '2026-08-05T00:00:00Z', 'operator', 'api', 'mcp.oauth.disconnect', $2)`
	readSignInPayload1431   = `SELECT after_state FROM admin_audit WHERE id = $1`
)

func hashed1431(key string) string { return "api_key_sha256:" + config.KeyHashID(key) }

var (
	// Until 2026.5.8 the REST API wrote "api_key:<key>"; the rest holds no key.
	written1431 = map[string]string{
		"api_key:sk-swarmd-acme.abc": hashed1431("sk-swarmd-acme.abc"),
		"api_key:hunter2":            hashed1431("hunter2"),
		"api_key:akey_x":             hashed1431("akey_x"),
		"api_key:" + akey1431:        "api_key:" + akey1431,
		"api_key:static":             "api_key:static",
		"api_key_id:" + akey1431:     "api_key_id:" + akey1431,
		hashed1431("k"):              hashed1431("k"),
		"telegram:42":                "telegram:42",
		"cli:somebody":               "cli:somebody",
		"unknown":                    "unknown",
	}
	// Until 2026.12.7 an MCP sign-in kept a key's last four characters. The
	// hyphen is no underscore: an unescaped LIKE 'api_key:%' matches it too.
	label1431 = map[string]string{
		"api-key:…wxyz":  "api-key:…",
		"api-key:…":      "api-key:…",
		"api-key:other":  "api-key:other",
		"session:sess_1": "session:sess_1",
		"operator":       "operator",
		hashed1431("k"):  hashed1431("k"),
	}
	// Until 2026.12.7 a CI trust kept up to ten characters of a static key.
	trustMakers1431 = map[string]string{
		"static:sk-adm…wxyz":                "static:…",
		"static:short:ab…":                  "static:…",
		"static:short:abcd":                 "static:…",
		"static:" + config.KeyHashID("k"):   "static:" + config.KeyHashID("k"),
		"static:" + strings.Repeat("z", 16): "static:…",
		"user:usr_1":                        "user:usr_1",
		akey1431:                            akey1431,
		"unknown":                           "unknown",
	}
)

// keyActorCase1431 is one column that named who acted.
type keyActorCase1431 struct {
	name, insert, read string
	rows               map[string]string // stored before, wanted after
	payload            bool              // the value is the actor of a JSON object
}

var keyActorCases1431 = []keyActorCase1431{
	{"audit principal", `INSERT INTO admin_audit (id, ts, principal, source, action) VALUES ($1, '2026-05-01T00:00:00Z', $2, 'api', 'x')`,
		`SELECT principal FROM admin_audit WHERE id = $1`, written1431, false},
	{"setup chat", `INSERT INTO project_wizard_sessions (id, operator_id, transcript, created_at, updated_at) VALUES ($1, $2, '[]', '2026-05-01T00:00:00Z', '2026-05-01T00:00:00Z')`,
		`SELECT operator_id FROM project_wizard_sessions WHERE id = $1`, written1431, false},
	{"hint", `INSERT INTO execution_hints (id, execution_id, content, created_by, created_at) VALUES ($1, 'e', 'x', $2, '2026-05-01T00:00:00Z')`,
		`SELECT created_by FROM execution_hints WHERE id = $1`, written1431, false},
	{"sign-in audit principal", `INSERT INTO admin_audit (id, ts, principal, source, action) VALUES ($1, '2026-08-05T00:00:00Z', $2, 'api', 'mcp.oauth.connect')`,
		`SELECT principal FROM admin_audit WHERE id = $1`, label1431, false},
	{"sign-in audit payload", insertSignInPayload1431, readSignInPayload1431, label1431, true},
	{"sign-in token", `INSERT INTO mcp_oauth_tokens (project_id, server_name, resource, client_id, access_token, connected_by, connected_at, updated_at) VALUES ($1, 's', 'r', 'c', 'at', $2, '2026-08-05T00:00:00Z', '2026-08-05T00:00:00Z')`,
		`SELECT connected_by FROM mcp_oauth_tokens WHERE project_id = $1`, label1431, false},
}

func (c keyActorCase1431) stored(v string) string {
	if c.payload {
		return `{"actor":"` + v + `","resource":"r"}`
	}
	return v
}

func (c keyActorCase1431) same(got, want string) bool {
	if !c.payload {
		return got == want
	}
	var m map[string]string
	return json.Unmarshal([]byte(got), &m) == nil && reflect.DeepEqual(m, map[string]string{"actor": want, "resource": "r"})
}

type keyActors1431 struct {
	t      *testing.T
	db     *sql.DB
	prefix string // marks the rows as this test's
	ph     *strings.Replacer
}

func (f keyActors1431) id(name, v string) string { return f.prefix + config.KeyHashID(name+v) }

func (f keyActors1431) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.db.ExecContext(context.Background(), f.ph.Replace(q), args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

func (f keyActors1431) read(q, id string) string {
	f.t.Helper()
	var got sql.NullString
	if err := f.db.QueryRowContext(context.Background(), f.ph.Replace(q), id).Scan(&got); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
	return got.String
}

func (f keyActors1431) clear() {
	for _, where := range []string{"admin_audit WHERE id", "project_wizard_sessions WHERE id", "execution_hints WHERE id", "mcp_oauth_tokens WHERE project_id"} {
		f.exec(`DELETE FROM ` + where + ` LIKE '` + f.prefix + `%'`)
	}
}

// only returns the one stored trust of tr's repository.
func (s trusts792) only(tr persistence.CompanionOIDCTrust) persistence.CompanionOIDCTrust {
	s.t.Helper()
	got, err := s.repo.OIDCTrustsForRepository(s.ctx, tr.Issuer, tr.RepositoryID)
	if err != nil || len(got) != 1 {
		s.t.Fatalf("trusts of repository %d: %v, %v", tr.RepositoryID, got, err)
	}
	return got[0]
}
