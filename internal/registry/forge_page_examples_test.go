package registry

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"gopkg.in/yaml.v3"
)

// A project file copied from the pages that explain the forge set-up loads.
// GitHub #1381: the GitHub page wrote the App's two ids in quotation marks, the
// whole file was refused for it, and the project was gone.
func TestForgePagesShowProjectFilesThatLoad(t *testing.T) {
	block := regexp.MustCompile("(?s)```yaml\n(.*?)```")
	examined := 0
	for _, page := range []string{"features/forge.md", "features/github.md", "features/gitlab.md"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "docs", "public", filepath.FromSlash(page)))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range block.FindAllSubmatch(b, -1) {
			examined++
			var p Project
			if err := yaml.Unmarshal(m[1], &p); err != nil {
				t.Errorf("%s: %v\n%s", page, err, m[1])
			}
		}
	}
	if examined < 3 {
		t.Errorf("only %d examples were found; a page has none", examined)
	}
}
