package ui

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// Every code that an action on a task can answer has words. uiSimpleFlip
// builds three codes from its verb; its calls name the verb.
func TestTaskNotices1541_EveryCodeHasWords(t *testing.T) {
	var codes []string
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "task_conversation.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	lit := func(e ast.Expr) string {
		if b, ok := e.(*ast.BasicLit); ok && b.Kind == token.STRING {
			s, _ := strconv.Unquote(b.Value)
			return s
		}
		return ""
	}
	actions := []string{
		"uiPostMessage", "uiAnswerCheckpoint", "uiAmendBrief", "uiPauseTask", "uiResumeTask",
		"uiApproveTask", "uiRejectTask", "uiCloseTask", "parkedCancelled", "uiSimpleFlip",
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || !slices.Contains(actions, fd.Name.Name) {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.ReturnStmt:
				if len(v.Results) == 1 {
					if c := lit(v.Results[0]); c != "" {
						codes = append(codes, c)
					}
				}
			case *ast.CallExpr:
				sel, ok := v.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "uiSimpleFlip":
					verb := lit(v.Args[4])
					codes = append(codes, verb, verb+"-stale", verb+"-failed")
				case "parkedCancelled":
					codes = append(codes, lit(v.Args[1]))
				}
			}
			return true
		})
	}
	codes = append(codes, "task-cancelled", "task-not-cancellable", "task-retried", "task-not-retriable", "post-mortem-ready")
	if len(codes) < 40 {
		t.Fatalf("found only %d codes: %v", len(codes), codes)
	}
	for _, c := range codes {
		if taskNotices[c].Text == "" {
			t.Errorf("the notice %q has no words", c)
		}
	}
}

func TestTaskPage1541_NoticeIsASentenceAndNeverTheLinksText(t *testing.T) {
	srv := NewServer(WithTaskRepository(&mocks.MockTaskRepository{
		GetFunc: func(context.Context, string) (*persistence.Task, error) {
			return &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusQueued}, nil
		},
		ListFunc: func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) { return nil, nil },
	}))
	page := func(notice string) string {
		rec := httptest.NewRecorder()
		srv.TaskDetail(rec, httptest.NewRequest(http.MethodGet, "/tasks/t1?notice="+notice, nil))
		assert.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	banner := regexp.MustCompile(`(?s)id="action-notice"[^>]*>\s*([^<]*?)\s*<`)
	got := banner.FindStringSubmatch(page("budget-clamped-no-increase"))
	if assert.Len(t, got, 2) {
		assert.Equal(t, "Not done: the project allows no higher budget for one task.", got[1])
	}
	assert.Nil(t, banner.FindStringSubmatch(page("Call+this+number")), "a link must not put its own words on the page")
	assert.NotContains(t, page("Call+this+number"), "Call this number")
}
