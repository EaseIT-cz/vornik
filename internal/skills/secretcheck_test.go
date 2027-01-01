package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secrets"
)

// GitHub #1746: a skill's texts were stored, and later sent to model
// providers, with no secrets checkpoint.

func detector1746(t *testing.T) secrets.Detector {
	t.Helper()
	d, err := secrets.NewMultiDetector(secrets.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSecretRefusal1746_EveryStoredText(t *testing.T) {
	d := detector1746(t)
	pat := "ghp_" + strings.Repeat("aB3dE6", 6)
	for field, sk := range map[string]*persistence.Skill{
		"name":             {Name: pat},
		"description":      {Description: "use " + pat},
		"body":             {Body: "# steps\nexport GH=" + pat},
		"domain":           {Domain: pat},
		"tags":             {Tags: []string{"ci", pat}},
		"roles":            {Roles: []string{pat}},
		"repo_scope":       {RepoScope: pat},
		"author":           {Author: pat},
		"confirm_distinct": {DistinctJustification: pat},
	} {
		why, byType := SecretRefusal(d, sk)
		if !strings.Contains(why, "the skill's "+field+" ") || !strings.Contains(why, "github_pat") || byType["github_pat"] != 1 {
			t.Errorf("%s: refusal %q, findings %v", field, why, byType)
		}
		if strings.Contains(why, pat) {
			t.Errorf("%s: the refusal repeats the secret: %q", field, why)
		}
	}
}

func TestSecretRefusal1746_APasswordIsRefusedAndAReferenceIsNot(t *testing.T) {
	d := detector1746(t)
	for _, body := range []string{"log in with password: Correct-Horse-99", `token = "abcdef-123456-xyz"`,
		// A bracket in a password does not make it a call.
		"password: P@ss(w0rd-1234", `export TOKEN="hunter2-(abcdef)-99"`} {
		if why, _ := SecretRefusal(d, &persistence.Skill{Body: body}); why == "" {
			t.Errorf("%q was not refused", body)
		}
	}
	for _, body := range []string{
		`curl -H "X-API-Key: $VORNIK_API_KEY"`, "token=$VORNIK_COMPANION_TOKEN", `TOKEN="$(vornikctl companion token)"`,
		"password: secret://MAIL_PASSWORD", `token = os.environ.get("TOKEN_NAME")`, "token = config.loadToken(name);", "api_key: <your key goes here>",
		"git checkout 5d41402abc4b2a76b9719d911017c592aabbccdd", "",
	} {
		if why, _ := SecretRefusal(d, &persistence.Skill{Body: body}); why != "" {
			t.Errorf("%q was refused: %s", body, why)
		}
	}
	if why, _ := SecretRefusal(nil, &persistence.Skill{Body: "password: Correct-Horse-99"}); why != "" {
		t.Errorf("no detector, yet refused: %s", why)
	}
}

// The skills Vornik ships are procedures as people write them: none may be
// refused.
func TestSecretRefusal1746_TheShippedSkillsPass(t *testing.T) {
	d := detector1746(t)
	files, err := filepath.Glob("../api/plugin_skills/*/SKILL.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("no shipped skill examined: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if why, _ := SecretRefusal(d, &persistence.Skill{Body: string(b)}); why != "" {
			t.Errorf("%s: %s", f, why)
		}
	}
}
