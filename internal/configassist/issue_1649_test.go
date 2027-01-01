package configassist

import (
	"errors"
	"strings"
	"testing"
)

// Regression for GitHub #1649, found at review (the throwaway test on
// configassist.Build): a password starting with `$` was treated as an
// environment reference, so it shipped to the model as written and
// residualSecret blessed it. The loader expands with os.Expand, which
// accepts a whole $NAME or ${NAME} form; anything else starting with `$`
// is a literal value, not a reference.
func TestBuild_DollarPrefixedLiteralIsRedacted(t *testing.T) {
	doc := `projectId: p
chat:
  api_token: $tr0ngPassw0rd-xyz
  password: prefix-${API_TOKEN}
  api_key: ${API_TOKEN}-suffix
  secret: $
  client_secret: $ecretWord
refs:
  api_token: $API_TOKEN
  password: ${API_TOKEN}
`
	root := writeTree(t, map[string]string{"projects/p.yaml": doc})
	s, err := Build(root, nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got := string(s.Files["projects/p.yaml"])
	for _, raw := range []string{"$tr0ngPassw0rd-xyz", "prefix-${API_TOKEN}", "${API_TOKEN}-suffix", "$ecretWord"} {
		if strings.Contains(got, raw) {
			t.Fatalf("a $-prefixed literal reached the snapshot (%s):\n%s", raw, got)
		}
	}
	// The bare `$` under a secret-named key is a literal too: the refs
	// block must keep its two references, so the only `$` left may be in
	// them.
	if n := strings.Count(got, "$"); n != 2 {
		t.Fatalf("expected exactly the two env references left, got %d $ signs:\n%s", n, got)
	}
	if !strings.Contains(got, "api_token: $API_TOKEN") || !strings.Contains(got, "password: ${API_TOKEN}") {
		t.Fatalf("whole $NAME / ${NAME} references must stay readable:\n%s", got)
	}
	if !strings.Contains(got, placeholderPrefix) {
		t.Fatalf("expected placeholders for the literals:\n%s", got)
	}
	if _, bad := residualSecret([]byte(doc)); !bad {
		t.Fatal("residualSecret must see a $-prefixed literal as a secret")
	}
}

// Regression for GitHub #1649: a quoted key in a file that does not parse
// takes the line pass, which knew no quoted keys, so the secret shipped
// verbatim. It must be redacted or the build refused — never shipped.
func TestBuild_QuotedKeyInUnparseableFile(t *testing.T) {
	cases := map[string]string{
		"double-quoted": `"api_token": "hunter2hunter2"`,
		"single-quoted": `'api_token': "hunter2hunter2"`,
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			doc := "projectId: p\n" + line + "\nbroken: \"unterminated\n"
			root := writeTree(t, map[string]string{"projects/p.yaml": doc})
			s, err := Build(root, nil, Limits{})
			if err != nil {
				if !errors.Is(err, ErrSecretRedactionIncomplete) {
					t.Fatalf("err = %v, want ErrSecretRedactionIncomplete", err)
				}
				if strings.Contains(err.Error(), "hunter2hunter2") {
					t.Fatal("the refusal itself leaked the secret")
				}
				if !strings.Contains(err.Error(), "api_token") {
					t.Fatalf("the refusal must name the key, got: %v", err)
				}
				return
			}
			defer s.Close()
			got := string(s.Files["projects/p.yaml"])
			if strings.Contains(got, "hunter2hunter2") {
				t.Fatalf("quoted secret key shipped verbatim in an unparseable file:\n%s", got)
			}
			if !strings.Contains(got, placeholderPrefix) {
				t.Fatalf("expected the secret to be placeholdered:\n%s", got)
			}
		})
	}
}

// A broken file with no secret-named line is still accepted: the line
// pass exists so an operator gets help repairing broken files.
func TestBuild_BrokenFileWithoutSecretStillAccepted(t *testing.T) {
	root := writeTree(t, map[string]string{
		"projects/p.yaml": "projectId: p\ngoal: be useful\nbroken: \"unterminated\n",
	})
	s, err := Build(root, nil, Limits{})
	if err != nil {
		t.Fatalf("a broken file without a secret must build: %v", err)
	}
	defer s.Close()
	if got := string(s.Files["projects/p.yaml"]); !strings.Contains(got, "goal: be useful") {
		t.Fatalf("non-secret content must survive:\n%s", got)
	}
}

// Direct sanitizeLines coverage for the branches the issue comment
// (2026-12-29) flagged as unexecuted: block scalars, named_secrets,
// quoted keys and the whole-reference rule.
func TestSanitizeLines_Branches(t *testing.T) {
	newSnap := func() *Snapshot { return &Snapshot{placeholders: map[string]placeholder{}} }

	t.Run("quoted key scalar", func(t *testing.T) {
		s := newSnap()
		out, leftover := s.sanitizeLines("p.yaml", []byte("\"api_token\": \"hunter2hunter2\"\nother: keep\n"))
		if leftover != "" || strings.Contains(string(out), "hunter2hunter2") || !strings.Contains(string(out), placeholderPrefix) {
			t.Fatalf("out=%q leftover=%q", out, leftover)
		}
		if !strings.Contains(string(out), "other: keep") {
			t.Fatalf("sibling must survive:\n%s", out)
		}
	})
	t.Run("block scalar under quoted secret key", func(t *testing.T) {
		s := newSnap()
		out, leftover := s.sanitizeLines("p.yaml", []byte("\"api_token\": |\n  hunter2hunter2\nnext: 1\n"))
		if leftover != "" || strings.Contains(string(out), "hunter2hunter2") {
			t.Fatalf("out=%q leftover=%q", out, leftover)
		}
		if !strings.Contains(string(out), "next: 1") {
			t.Fatalf("line after the block must survive:\n%s", out)
		}
	})
	t.Run("named_secrets scalar value", func(t *testing.T) {
		s := newSnap()
		out, leftover := s.sanitizeLines("p.yaml", []byte("named_secrets:\n  - name: PEM\n    value: hunter2hunter2secret\n"))
		if leftover != "" || strings.Contains(string(out), "hunter2hunter2") {
			t.Fatalf("out=%q leftover=%q", out, leftover)
		}
		if !strings.Contains(string(out), "name: PEM") {
			t.Fatalf("the secret's name must stay editable:\n%s", out)
		}
	})
	t.Run("named_secrets block scalar value", func(t *testing.T) {
		s := newSnap()
		out, leftover := s.sanitizeLines("p.yaml", []byte("named_secrets:\n  - name: PEM\n    value: |\n      hunter2hunter2\nnext: 1\n"))
		if leftover != "" || strings.Contains(string(out), "hunter2hunter2") {
			t.Fatalf("out=%q leftover=%q", out, leftover)
		}
		if !strings.Contains(string(out), "next: 1") || !strings.Contains(string(out), "name: PEM") {
			t.Fatalf("siblings must survive:\n%s", out)
		}
	})
	t.Run("dollar literal redacted, whole references kept", func(t *testing.T) {
		s := newSnap()
		out, leftover := s.sanitizeLines("p.yaml", []byte("api_token: $tr0ngPassw0rd-xyz\napi_key: $API_TOKEN\npassword: ${API_TOKEN}\nsecret: prefix-${API_TOKEN}\n"))
		if leftover != "" {
			t.Fatalf("leftover = %q", leftover)
		}
		got := string(out)
		if strings.Contains(got, "$tr0ngPassw0rd-xyz") || strings.Contains(got, "prefix-${API_TOKEN}") {
			t.Fatalf("$-prefixed literals must be redacted:\n%s", got)
		}
		if !strings.Contains(got, "api_key: $API_TOKEN") || !strings.Contains(got, "password: ${API_TOKEN}") {
			t.Fatalf("whole references must stay:\n%s", got)
		}
	})
	t.Run("secret-named line the line pass cannot read is a leftover", func(t *testing.T) {
		s := newSnap()
		// A block-scalar indicator with no body: nothing was redacted and
		// the key is secret-named, so the file must be refused upstream.
		_, leftover := s.sanitizeLines("p.yaml", []byte("api_token: |\nnext: 1\n"))
		if leftover != "api_token" {
			t.Fatalf("leftover = %q, want api_token", leftover)
		}
	})
}

// GitHub #1649, found in the review of the change: in a file that does not
// parse, a secret on the line below its key, in a list or inside `{...}` was
// not seen by the line pass. The file is refused; its harmless forms are not.
func TestBuild_ASecretTheLinePassCannotRedactIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		lines   string
		refused bool
	}{
		"value on the next line":   {"api_token:\n  hunter2hunter2\n", true},
		"after a comment":          {"api_token: # prod\n\n  hunter2hunter2\n", true},
		"quoted key":               {"\"api_token\":\n  hunter2hunter2\n", true},
		"list item, same indent":   {"api_token:\n- hunter2hunter2\n", true},
		"flow mapping":             {"chat: {model: x, api_token: hunter2hunter2}\n", true},
		"flow mapping, quoted":     {"chat: {\"api_token\": \"hunter2hunter2\"}\n", true},
		"list of flow mappings":    {"chat: [{api_token: 'hunter2hunter2'}]\n", true},
		"nested mapping":           {"api_token:\n  model: x\n", false},
		"reference on next line":   {"api_token:\n  ${API_TOKEN}\n", false},
		"no value":                 {"api_token:\ngoal: x\n", false},
		"flow with a reference":    {"chat: {api_token: $API_TOKEN}\n", false},
		"flow without a secret":    {"chat: {model: x}\n", false},
		"next line, same indent":   {"api_token:\nhunter2hunter2\n", true},
		"next line, less indent":   {"  api_token:\nhunter2hunter2\n", true},
		"flow over two lines":      {"chat: {model: x,\n  api_token: hunter2hunter2}\n", true},
		"flow, value on next line": {"chat: {api_token:\n  hunter2hunter2}\n", true},
		"flow below its key":       {"chat:\n  {api_token: hunter2hunter2}\n", true},
		"value over two lines":     {"api_token: hunter2\n  hunter2\ngoal: x\n", true},
		"value, same indent":       {"api_token: hunter2\nhunter2\ngoal: x\n", true},
		"value after a comment":    {"api_token: hunter2\n# prod\n  hunter2\n", true},
		"quote closed later":       {"api_token: \"hunter2\nhunter2\"\n", true},
		"quote opened, then value": {"api_token: \"\n  hunter2hunter2\"\n", true},
		"next key of a list item":  {"named_secrets:\n  - value: hunter2hunter2\n    name: PEM\n", false},
		"comment below, deeper":    {"api_token: hunter2hunter2\n  # prod\ngoal: x\n", false},
		"flow that never closes":   {"chat: {model: x,\n  api_token: hunter2hunter2\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			root := writeTree(t, map[string]string{"projects/p.yaml": "projectId: p\n" + c.lines + "broken: \"unterminated\n"})
			s, err := Build(root, nil, Limits{})
			if s != nil {
				defer s.Close()
			}
			if got := errors.Is(err, ErrSecretRedactionIncomplete); got != c.refused {
				t.Fatalf("refused = %v (%v), want %v", got, err, c.refused)
			}
			if err != nil && !c.refused {
				t.Fatalf("a harmless file did not build: %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "hunter2") {
				t.Fatal("the refusal shows the secret")
			}
		})
	}
}
