package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1086 (enterprise-packaging-design.md, amendment 2026-12-11): the
// owner export's scrub uses strong patterns only, never the entropy
// heuristic. A 2026.12.2 export rewrote 3,992 of 4,081 artifact paths and 94
// chunk source names as [REDACTED:entropy]; an AWS key must still go.
func TestScrubDumpFile1086_KeepsIdsAndRedactsAStrongSecret(t *testing.T) {
	// The shape that was rewritten: a mixed-case message id, as in an email
	// attachment path (synthetic, base64 of plain text). Hex ids carry too
	// little entropy per character to trip the heuristic.
	const messageID = "Qm9va3MtYW5kLW5vdGVzLWZyb20tdGhlLWxpYnJhcnktMjAyNg_at_mail.example.com"
	const aws = "AKIAIOSFODNN7EXAMPLE"
	dump := filepath.Join(t.TempDir(), "db.sql")
	body := "COPY public.artifacts (id, storage_path) FROM stdin;\n" +
		"a1\t/data/artifacts/p/exec_1/Notes " + messageID + ".md\n" +
		"COPY public.project_memory_chunks (id, source_name, content) FROM stdin;\n" +
		"c1\tpage-" + messageID + "\tthe access key is " + aws + "\n\\.\n"
	if err := os.WriteFile(dump, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := scrubDumpFile(dump); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dump)
	if n := strings.Count(string(got), messageID); n != 2 {
		t.Errorf("the message id survives %d of 2 times: an id is not a secret\n%s", n, got)
	}
	if strings.Contains(string(got), aws) {
		t.Errorf("the AWS key survived the scrub:\n%s", got)
	}
	if strings.Contains(string(got), "REDACTED:entropy") {
		t.Errorf("the entropy heuristic ran:\n%s", got)
	}
}

func writeConfigFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// GitHub #1083: the owner export carries Markdown config (swarms, workflows)
// with front matter redacted and body intact, refuses (names, does not ship,
// does not abort on) a file it cannot redact, and reports what it left out.
func TestRedactConfigTree1083_CarriesMarkdownAndRefusesWhatItCannotRedact(t *testing.T) {
	const token = "ghp_frontmatter0123456789abcdefghijABCDEF"
	src, dst := t.TempDir(), t.TempDir()
	writeConfigFile(t, src, "projects/p.yaml", "projectId: p\nswarmId: s\n")
	writeConfigFile(t, src, "swarms/s.md", "---\nid: s\nroles:\n  - name: lead\n    api_key: "+token+"\n---\n\n## Role prompts\n\nYou are the lead.\n")
	writeConfigFile(t, src, "workflows/w.md", "---\nid: w\nentrypoint: a\n---\n\nThe workflow body.\n")
	writeConfigFile(t, src, "notes/readme.md", "No front matter here.\n")
	writeConfigFile(t, src, "swarms/broken.md", "---\nid: broken\n\nnever closed\n")
	writeConfigFile(t, src, "projects/bad.yaml", "projectId: [unclosed\n")
	writeConfigFile(t, src, "secrets.env", "TOKEN=x\n")
	writeConfigFile(t, src, "swarms/old.md.bak", "---\nid: old\n---\n")
	if err := os.Symlink(filepath.Join(src, "projects/p.yaml"), filepath.Join(src, "projects/link.yaml")); err != nil {
		t.Fatal(err)
	}

	rep, err := redactConfigTree(src, dst)
	if err != nil {
		t.Fatalf("one bad file must not abort the export: %v", err)
	}
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(dst, rel))
		if err != nil {
			t.Fatalf("%s not exported: %v", rel, err)
		}
		return string(b)
	}
	sw := read("swarms/s.md")
	if strings.Contains(sw, token) || !strings.Contains(sw, "You are the lead.") || !strings.HasPrefix(sw, "---\n") {
		t.Errorf("swarm: front matter must be redacted and the body kept:\n%s", sw)
	}
	if !strings.Contains(read("workflows/w.md"), "The workflow body.") {
		t.Error("workflow body lost")
	}
	if read("notes/readme.md") != "No front matter here.\n" {
		t.Error("a .md without front matter is scrubbed whole, not changed")
	}
	read("projects/p.yaml")
	for _, rel := range []string{"swarms/broken.md", "projects/bad.yaml", "secrets.env", "swarms/old.md.bak", "projects/link.yaml"} {
		if _, err := os.Lstat(filepath.Join(dst, rel)); err == nil {
			t.Errorf("%s reached the export", rel)
		}
	}
	if rep.Kept != 4 || rep.Skipped != 5 {
		t.Errorf("kept %d, skipped %d; want 4 and 5", rep.Kept, rep.Skipped)
	}
	line := rep.String()
	for _, want := range []string{"4 kept", "3 .md", "5 skipped", "2 refused", "projects/bad.yaml:", "swarms/broken.md:", ".env"} {
		if !strings.Contains(line, want) {
			t.Errorf("the report %q does not say %q", line, want)
		}
	}
}

// Code review 3067: a refused file's reason never quotes the file, since a
// yaml.v3 error can carry the offending value and the report is printed.
func TestRefusalReason1083_QuotesNothing(t *testing.T) {
	const secret = "s3cr3t-value-in-a-bad-file"
	src, dst := t.TempDir(), t.TempDir()
	writeConfigFile(t, src, "projects/bad.yaml", "key: !!int "+secret+"\n")
	rep, err := redactConfigTree(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if line := rep.String(); strings.Contains(line, secret) || !strings.Contains(line, "projects/bad.yaml:") {
		t.Fatalf("the report must name the file and quote none of it: %q", line)
	}
}
