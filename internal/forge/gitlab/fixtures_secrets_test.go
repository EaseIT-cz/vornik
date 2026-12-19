package gitlab

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

// gitlabSecretShape matches the token formats GitLab issues: personal,
// project and group access tokens (glpat-), runner authentication tokens
// (glrt-), CI build tokens (glcbt-), deploy tokens (gldt-), and runner
// registration tokens (GR1348941), plus a runners_token field with any
// value but the placeholder.
var gitlabSecretShape = regexp.MustCompile(`gl(pat|rt|cbt|dt)-[A-Za-z0-9_-]{8,}|GR1348941[A-Za-z0-9_-]{8,}|"runners_token"\s*:\s*"(?:[^"R]|R[^E])[^"]*"`)

// TestFixturesCarryNoGitLabTokens: the 2026.12.5 Community publish was
// refused by GitHub push protection because testdata/api/project_by_path.json,
// recorded from a throwaway GitLab for #1133, carried that instance's runner
// registration token in runners_token. Recorded answers are redacted before
// they are committed; this test refuses one that is not.
func TestFixturesCarryNoGitLabTokens(t *testing.T) {
	examined := 0
	err := filepath.WalkDir("testdata", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if repowalk.SkipDir("testdata", path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		examined++
		if loc := gitlabSecretShape.FindIndex(b); loc != nil {
			t.Errorf("%s carries a GitLab token at byte %d; redact recorded answers before committing them", path, loc[0])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if examined == 0 {
		t.Fatal("no fixtures examined; the testdata walk found nothing")
	}
	t.Logf("examined %d fixtures", examined)
}
