package report

import (
	"context"
	"strings"
	"testing"
)

// journal1727 is what a daemon writes, with invented names.
const journal1727 = `Dec 30 21:14:02 ws-0042 vornik[4121]: {"level":"error","component":"autonomy","project_id":"acme-payroll","task_id":"task_20261230_ab12","error":"dial tcp pg.int.acme.example:5432: connect: connection refused","time":"2026-12-30T21:14:02Z","caller":"executor.go:2918","message":"autonomy tick failed"}
Dec 30 21:14:05 ws-0042 vornik[4121]: {"level":"error","project":"acme-payroll","project_dir":"/srv/vornik/projects/acme-payroll","error":"Post \"https://llm.acme.example:8443/v1/teams/salaries/chat?key=1\": context deadline exceeded","message":"model call failed"}
Dec 30 21:14:07 ws-0042 vornik[4121]: {"level":"error","error":"dial tcp: lookup erpbox on 10.1.2.3:53: no such host","path":"/opt/acme/erp/export.csv","message":"mcp connect failed"}
Dec 30 21:14:09 ws-0042 vornik[4121]: {"level":"error","chat_id":-100200300400,"user_id":"jdoe","error":"swarm \"acme-ledger\" has no role lead","message":"dispatch failed"}
Dec 30 21:14:11 ws-0042 vornik[4121]: {"level":"error","error":"failed to connect to ` + "`user=ledger database=salaries`" + `: pg.int.acme.example:5432 (pg.int.acme.example): timeout","message":"storage"}
Dec 30 21:14:12 ws-0042 vornik[4121]: panic: runtime error: index out of range [3] in vornik.io/vornik/internal/executor.(*Executor).run
Dec 30 21:14:13 ws-0042 vornik[4121]: {"level":"error","error":"Get \"https://api.openai.com/v1/models\": 401; see /etc/vornik/config.yaml key server.address","message":"probe of qwen3:14b"}`

var own1727 = Names{Projects: []string{"acme", "acme-payroll"}, Swarms: []string{"acme-ledger"}, Workflows: []string{"month-end"}}

func body1727(t *testing.T, names Names, checks ...Check) string {
	t.Helper()
	body, err := AnonymizeBody(BodyInput{Version: "2027.1.0", Edition: "community", OS: "linux", Arch: "amd64",
		Hostname: "ws-0042", Checks: checks, Names: names, Symptom: "month-end stops, also in project 'acme-payroll'; git.acme.example/finance/books is up"})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// The regression of GitHub #1727 (audit #1697, lane 10, F12): the public body
// carried project ids, other machines' names, internal URLs and paths outside the
// home directory. The lines come through the real journal reader.
func TestAnonymizeBody1727_ARealLogNamesNothingOfTheReporters(t *testing.T) {
	orig := journalRun
	journalRun = func(context.Context, int) ([]byte, error) { return []byte(journal1727), nil }
	t.Cleanup(func() { journalRun = orig })
	journal := JournalTail(context.Background())
	if len(journal.Items) != 7 {
		t.Fatalf("the journal reader kept %d of 7 lines", len(journal.Items))
	}
	doctor := Check{Name: "spend_caps", Status: "warn", Message: "acme-payroll: no $ cap",
		Items: []string{"month-end: step 2 has no gate (project=acme, status=RUNNING)", "/srv/vornik/projects/acme-payroll: orphan"}}

	for name, names := range map[string]Names{"names known": own1727, "names unknown": {}} {
		t.Run(name, func(t *testing.T) {
			checks := []Check{journal}
			leaks := []string{"acme.example", "pg.int", "llm.", "erpbox", "salaries", "/srv", "/opt", "erp/", "jdoe", "200300400",
				"acme-ledger", "user=ledger", "books", "ws-0042", "10.1.2.3", "?key"}
			if len(names.Projects) > 0 {
				checks = append(checks, doctor)
				leaks = append(leaks, "acme", "month-end")
			}
			body := body1727(t, names, checks...)
			for _, leak := range leaks {
				if strings.Contains(body, leak) {
					t.Errorf("the public body has %q:\n%s", leak, body)
				}
			}
			// What a maintainer works with is still there.
			for _, keep := range []string{"connection refused", "executor.go:2918", "task_20261230_ab12", "no such host", ":5432", ":8443",
				"has no role lead", "vornik.io/vornik/internal/executor.(*Executor).run", "https://api.openai.com/v1/models",
				"/etc/vornik/config.yaml", "server.address", "qwen3:14b", "autonomy"} {
				if !strings.Contains(body, keep) && !cutOff(journal, keep) {
					t.Errorf("the body lost %q:\n%s", keep, body)
				}
			}
			if host := "dial tcp <host-1>:5432"; !strings.Contains(body, host) && !strings.Contains(body, "dial tcp <host-2>:5432") {
				t.Errorf("no placeholder with the port:\n%s", body)
			}
		})
	}
}

// cutOff: a line is rendered up to maxCheckItemBytes, so what stands behind that
// is absent for a reason that has nothing to do with the names.
func cutOff(c Check, want string) bool {
	for _, it := range c.Items {
		if i := strings.Index(it, want); i >= 0 && i < maxCheckItemBytes-40 {
			return false
		}
	}
	return true
}

func TestPlaceholders1727(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"the same value, the same placeholder", `db.acme.example and db.acme.example, then dc.acme.example`, `<host-1> and <host-1>, then <host-2>`},
		{"a known name in a field and in prose", `"project_id":"acme-payroll" ACME-payroll acme`, `"project_id":"<project-1>" <project-1> <project-2>`},
		{"a field cut off", `"project_id":"unkn…`, `"project_id":"<project-1>`},
		{"JSON quoted in JSON", `{"error":"{\"project\":\"other\"}"}`, `{"error":"{\"project\":\"<project-1>\"}"}`},
		{"a route keeps its shape", `GET /api/v1/projects/other/tasks?x=1 404`, `GET /api/v1/projects/<project-1>/tasks 404`},
		{"this machine, in a URL too", `http://ws-0042:8080/x on ws-0042`, `http://<host>:8080/<path-1> on <host>`},
		{"the daemon's own address", `http://localhost:8080/api/v1/doctor`, `http://localhost:8080/api/v1/doctor`},
		{"credentials in a URL", `postgres://vornik:pw@db.acme.example:5432/books`, `postgres://<host-1>:5432/<path-1>`},
		{"an address in a URL", `https://10.1.2.3:8443/x`, `https://<ip>:8443/<path-1>`},
		{"an IPv6 address in a URL", `https://[fd00:1234::1]:8443/x`, `https://<ip>:8443/<path-1>`},
		{"a URL without a path", `https://wiki.acme.example and https://wiki.acme.example/`, `https://<host-1> and https://<host-1>/`},
		{"a host field with a port", `addr=db.acme.example:5432`, `addr=<host-1>:5432`},
		{"an empty field", `"project":"" and "host":""`, `"project":"" and "host":""`},
		{"a project with the name of a field or a package", `{"acme":1} vornik.io/vornik/acme/x.Run`, `{"acme":1} vornik.io/vornik/acme/x.Run`},
		{"an image of a private registry", `registry.acme.example/tools/agent:latest`, `<host-1>/<path-1>:latest`},
		{"an e-mail address", `ops@acme.example`, `<email>`},
		{"a file keeps its kind", `open /srv/x/plan.yaml: no such file`, `open <path-1>.yaml: no such file`},
		{"a home path", `/home/someone/x/y`, `<path>`},
		{"code and settings", `context.Canceled net.OpError anonymize.go:12 config.yaml project.id telegram.enabled 12:30:01 and/or 1/2 v1.26.9 localhost/vornik-agent:latest`,
			`context.Canceled net.OpError anonymize.go:12 config.yaml project.id telegram.enabled 12:30:01 and/or 1/2 v1.26.9 localhost/vornik-agent:latest`},
		{"the product and a longer word", `vornik acmes`, `vornik acmes`},
		{"a short name in an unknown longer one", `acme-pay acme-payrolls mcp__acme__list`, `<project-1>-pay <project-1>-payrolls mcp__<project-1>__list`},
		{"a volume of a container", `-v /app/in:/srv/x:ro`, `-v <path-1>:<path-2>:ro`},
		{"a route without a scheme", `0.0.0.0:8080/api/v1/projects/other`, `<ip>:8080/api/v1/projects/<project-1>`},
		{"prose", `the project is not found; not supported, on time; read the user guide`, `the project is not found; not supported, on time; read the user guide`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPlaceholders("ws-0042", Names{Projects: []string{"vornik", "acme", "acme-payroll"}})
			if got := scrubIdentity("ws-0042")(p.replace(tc.in)); got != tc.want {
				t.Errorf("\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

// A project named like a check must not rename the check.
func TestAnonymizeBody1727_CheckNamesStay(t *testing.T) {
	body := body1727(t, Names{Projects: []string{"database"}}, Check{Name: "database", Status: "fail", Message: "refused"})
	if !strings.Contains(body, "`database` = fail") {
		t.Errorf("the check's name is gone:\n%s", body)
	}
}

// An agent's task log goes through the line scrubber and keeps the names: its
// reader works in that project.
func TestLineScrubber1727_KeepsProjectNames(t *testing.T) {
	scrub, err := NewLineScrubber("ws-0042")
	if err != nil {
		t.Fatal(err)
	}
	line := `{"project_id":"acme-payroll","error":"lookup db.acme.example"}`
	if got, withheld := scrub(line); got != line || withheld {
		t.Errorf("got %q, withheld %v", got, withheld)
	}
}
