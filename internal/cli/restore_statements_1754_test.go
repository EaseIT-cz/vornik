package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func dump1754(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "db.sql")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// GitHub #1754: the SQL of an archive ran as it was, with the rights of the
// daemon's role, which is a superuser in the quickstart, compose and Helm.
// Found at: review, observed at integration (a real server).
func TestCheckDumpStatements_1754(t *testing.T) {
	const head = "--\n-- PostgreSQL database dump\n--\n\nSET statement_timeout = 0;\n" // 5 lines
	for name, c := range map[string]struct {
		sql  string
		want []string
	}{
		"to program":          {"COPY (SELECT 1) TO PROGRAM 'id';\n", []string{"COPY ... PROGRAM", "line 6 "}},
		"from program":        {"CREATE TABLE a (b text);\nCOPY a FROM PROGRAM 'id';\n", []string{"COPY ... PROGRAM", "line 7 "}},
		"over lines":          {"\ncopy a\n  to -- a note\n  program\n  $x$id$x$;\n", []string{"COPY ... PROGRAM", "line 7 "}},
		"a comment between":   {"COPY a TO/**/PROGRAM'id';\n", []string{"COPY ... PROGRAM"}},
		"without a newline":   {"COPY a TO PROGRAM E'id'", []string{"COPY ... PROGRAM", "line 6 "}},
		"in a function":       {"CREATE FUNCTION f() RETURNS void LANGUAGE sql AS $$\nSELECT 1;\nCOPY a TO PROGRAM 'id';\n$$;\n", []string{"COPY ... PROGRAM", "line 8 "}},
		"after a data block":  {"COPY public.a (b) FROM stdin;\nx\n\\.\nCOPY a TO PROGRAM 'id';\n", []string{"COPY ... PROGRAM", "line 9 "}},
		"foreign extension":   {"CREATE EXTENSION IF NOT EXISTS plpython3u WITH SCHEMA public;\n", []string{`"plpython3u"`, "line 6 "}},
		"quoted extension":    {"CREATE EXTENSION \"uuid-ossp\";\n", []string{`"uuid-ossp"`}},
		"the product's own":   {"CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA public;\nCREATE EXTENSION IF NOT EXISTS PG_TRGM;\n", nil},
		"already in target":   {"CREATE EXTENSION IF NOT EXISTS pg_stat_statements WITH SCHEMA public;\n", nil},
		"words in the data":   {"COPY public.a (b) FROM stdin;\nCOPY a TO PROGRAM 'id';\nCREATE EXTENSION plpython3u;\n\\.\n\nSELECT 1;\n", nil},
		"words in a comment":  {"COMMENT ON TABLE a IS 'copy the plan to program managers';\n", nil},
		"an empty data block": {"COPY public.a (b) FROM stdin;\n\\.\n", nil},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkDumpStatements(dump1754(t, head+c.sql), []string{"plpgsql", "pg_stat_statements"})
			if c.want == nil {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted")
			}
			for _, w := range append(c.want, "Nothing was changed") {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%q is not in: %v", w, err)
				}
			}
		})
	}
}

func TestWarnSuperuser_1754(t *testing.T) {
	var b strings.Builder
	warnSuperuser(&b, false, "vornik")
	if b.Len() != 0 {
		t.Errorf("an ordinary role is warned about: %s", b.String())
	}
	warnSuperuser(&b, true, "vornik")
	if !strings.Contains(b.String(), `"vornik" is a PostgreSQL superuser`) {
		t.Errorf("no warning: %q", b.String())
	}
}
