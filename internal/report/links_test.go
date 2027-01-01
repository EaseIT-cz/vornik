package report

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/secrets"
)

// GitHub #1819: a field that the form does not have is dropped by GitHub
// without a word, and the person's text with it.
func TestFormURL1819(t *testing.T) {
	for kind, want := range map[string]map[string]string{
		KindBug:     {"template": "bug_report.yml", "version": "2027.1.1", "what_happened": "it broke"},
		KindFeature: {"template": "feature_request.yml", "problem": "it broke"},
	} {
		u, err := url.Parse(FormURL(kind, "a title", "2027.1.1", "it broke"))
		if err != nil || u.Host+u.Path != "github.com/EaseIT-cz/vornik/issues/new" {
			t.Fatalf("%s: %v %v", kind, u, err)
		}
		q := u.Query()
		for k, v := range want {
			if q.Get(k) != v {
				t.Errorf("%s: %s = %q, want %q", kind, k, q.Get(k), v)
			}
		}
		raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "ISSUE_TEMPLATE", q.Get("template")))
		if err != nil {
			t.Fatal(err)
		}
		var form struct {
			Body []struct {
				ID string `yaml:"id"`
			} `yaml:"body"`
		}
		if err := yaml.Unmarshal(raw, &form); err != nil {
			t.Fatal(err)
		}
		ids := map[string]bool{"template": true, "title": true}
		for _, f := range form.Body {
			ids[f.ID] = true
		}
		for k := range q {
			if !ids[k] {
				t.Errorf("%s: the form %s has no field %q", kind, q.Get("template"), k)
			}
		}
	}
}

// A long text is cut at a character and says so.
func TestFormURL1819_LongText(t *testing.T) {
	u, _ := url.Parse(FormURL(KindFeature, "t", "v", strings.Repeat("příliš žluťoučký ", 2000)))
	text := u.Query().Get("problem")
	if len(u.String()) > urlMaxBytes || !strings.Contains(text, "truncated") || strings.ContainsRune(text, '\uFFFD') {
		t.Errorf("%d bytes, ends %q", len(u.String()), text[max(0, len(text)-120):])
	}
}

func TestSearchURL1819(t *testing.T) {
	for text, want := range map[string]string{
		"The bot stopped answering in Slack threads":                 "is:issue answering stopped threads",
		"login on <hostname> as <email> with [REDACTED:token] fails": "is:issue login fails",
		"task-77 on a b": "",
		"I wish Vornik could show tasks in a calendar": "is:issue calendar tasks",
		"Nefunguje hlášení chyb":                       "is:issue nefunguje hlášení",
	} {
		got := ""
		if raw := SearchURL(text); raw != "" {
			u, err := url.Parse(raw)
			if err != nil || u.Host+u.Path != "github.com/EaseIT-cz/vornik/issues" {
				t.Fatalf("%q: %v", raw, err)
			}
			got = u.Query().Get("q")
		}
		if got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

// A title longer than a link may be leaves no room for the text: the link still
// opens the form, and says that the text was cut.
func TestFormURL1819_NoRoomForTheText(t *testing.T) {
	u, err := url.Parse(FormURL(KindBug, strings.Repeat("t", urlMaxBytes), "v", "the text"))
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("what_happened"); strings.Contains(got, "the text") || !strings.Contains(got, "truncated") {
		t.Errorf("what_happened = %q", got)
	}
}

// What the person wrote goes into a public link: no secret, mail address or
// host name of theirs may be in it.
func TestAnonymizeText1819(t *testing.T) {
	token := "ghp_" + strings.Repeat("a1B2", 9)
	got, err := AnonymizeText("login on buildbox.example.org as jana@example.org with "+token+" fails", "buildbox.example.org")
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"buildbox", "jana", token} {
		if strings.Contains(got, private) {
			t.Errorf("%q is in %q", private, got)
		}
	}
	if !strings.HasPrefix(got, "login on ") || !strings.HasSuffix(got, " fails") {
		t.Errorf("the person's own words are lost: %q", got)
	}
}

// Without the secret detector nothing may go out.
func TestAnonymizeText1819_RefusesWithoutTheDetector(t *testing.T) {
	orig := newDetector
	newDetector = func() (*secrets.MultiDetector, error) { return nil, errors.New("boom") }
	defer func() { newDetector = orig }()
	if got, err := AnonymizeText("it broke", ""); got != "" || !errors.Is(err, errAnonymize) {
		t.Errorf("got %q, %v", got, err)
	}
}
