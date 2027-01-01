package registry

import (
	"reflect"
	"strings"
	"testing"
)

// GitHub #1275: the reference is generated from this tag. It must say that the
// list restricts together with the role's, and whom it does not restrict.
func TestProjectToolListDocNamesItsScope_1275(t *testing.T) {
	f, ok := reflect.TypeOf(ProjectPermissions{}).FieldByName("AllowedTools")
	if !ok {
		t.Fatal("ProjectPermissions.AllowedTools is gone; drop this test and the doctor check project_tool_list")
	}
	doc := f.Tag.Get("doc")
	for _, want := range []string{"only when this list and its own roles[].permissions.allowedTools", "Empty means no restriction", "chat assistant and missions"} {
		if !strings.Contains(doc, want) {
			t.Errorf("the doc text lacks %q: %q", want, doc)
		}
	}
}
