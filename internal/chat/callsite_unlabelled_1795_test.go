package chat

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

// GitHub #1795: TestEveryCallSiteIsClassified sees only a call that carries a
// label. Five callers of a model carried none and wrote no usage row, so their
// cost was outside the ledger and outside every spending limit. This test
// starts from the call instead: a function that calls a model either sets a
// label, which the registry then classifies, or stands here with a reason.
//
// Its limits: it matches method names and argument counts, not types, so a
// provider called through a wrapper of another shape is not seen; and a label
// or an entry says that somebody decided, not that a row is written. The
// components' own tests prove the row.

// providerCalls is the methods of Provider that call a model, with their
// number of arguments.
var providerCalls = map[string]int{"Complete": 2, "CompleteWithTools": 3, "CompleteWithToolsStream": 4}

// unlabelledCallers is every function that calls a model and sets no label
// itself, by "file function".
var unlabelledCallers = map[string]string{
	// Recorded, by the function named here.
	"internal/api/chat_proxy.go serveBufferedChat":                         "labelled by its caller handleChatCompletions; recordChatAPIUsage or the agent's own report",
	"internal/api/chat_proxy_stream.go streamChatCompletion":               "as serveBufferedChat",
	"internal/api/chat_proxy_responses_fit.go keep":                        "a wrapper that the chat proxy calls; the proxy records",
	"internal/api/ollama_proxy.go OllamaChat":                              "recordChatAPIUsage",
	"internal/api/ollama_proxy.go OllamaGenerate":                          "recordChatAPIUsage",
	"internal/fixitdoctor/service.go runTurn":                              "its own recordUsage",
	"internal/llmjudge/llmjudge.go completeWithRetry":                      "labelled by CompleteJudgeWithRetry; the judge that calls it records",
	"internal/postmortem/explainer.go Generate":                            "its own recordUsage",
	"internal/projectwizard/wizard.go Converse":                            "recordUsage",
	"internal/projectwizard/composer_engine.go arbitrateTier3":             "its own recordUsage",
	"internal/service/agentadmin_preview_calls.go Complete":                "the preview's wrapper; its call records, source workflow_preview",
	"internal/service/agentadmin_preview_calls.go CompleteWithTools":       "as Complete",
	"internal/service/agentadmin_preview_calls.go CompleteWithToolsStream": "as Complete",
	"internal/ui/assistant_llm_chat.go Complete":                           "an adapter; the page that calls it runs recordAssistantUsage",
	"internal/ui/assistant_llm_provider.go Complete":                       "as assistant_llm_chat.go",

	// Not recorded.
	"internal/telegram/handlers.go handleSummarize": "NOT RECORDED in 2027.1.x: /summarize. 2027.2.0 records it (GitHub #1579)",

	// Not a provider of the daemon.
	"internal/agentbench/bare.go runMatched":      "the benchmark's own model client; it keeps its own cost figures",
	"internal/agentbench/bare.go attempt":         "as runMatched",
	"internal/membench/judge.go Judge":            "the memory benchmark's own model client",
	"internal/membench/judge.go Answer":           "as Judge",
	"internal/cli/bench_llm.go preflightBenchLLM": "the memory benchmark's own model client",
}

func TestEveryProviderCallHasALabelOrAReason(t *testing.T) {
	root := repoRoot(t)
	files, labelled, unlabelled := discoverProviderCallers(t, root)
	if files < 100 || labelled < 5 {
		t.Fatalf("examined %d files and found %d labelled callers: the scanner is broken, not the code", files, labelled)
	}
	t.Logf("examined %d files: %d callers with a label, %d without", files, labelled, len(unlabelled))
	for caller := range unlabelled {
		if strings.TrimSpace(unlabelledCallers[caller]) == "" {
			t.Errorf("%s calls a model without a call-site label.\n"+
				"Record its cost with an llmspend.Recorder and set chat.WithCallSite in the same function, "+
				"or say in unlabelledCallers who records it, or why nobody does.", caller)
		}
	}
	for caller := range unlabelledCallers {
		path, _, _ := strings.Cut(caller, " ")
		if _, err := os.Stat(filepath.Join(root, path)); os.IsNotExist(err) {
			continue // the Community tree leaves some files out
		}
		if !unlabelled[caller] {
			t.Errorf("unlabelledCallers lists %q, which no longer calls a model without a label; remove it", caller)
		}
	}
}

func discoverProviderCallers(t *testing.T, root string) (files, labelled int, unlabelled map[string]bool) {
	t.Helper()
	unlabelled = map[string]bool{}
	for _, sub := range []string{"internal", "cmd"} {
		base := filepath.Join(root, sub)
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel := filepath.ToSlash(mustRel(root, path))
			if d.IsDir() {
				// internal/chat is the providers and their wrappers; repotest is test code.
				if repowalk.SkipDir(base, path, d.Name(), "testdata") || rel == "internal/chat" || rel == "internal/persistence/repotest" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			files++
			for _, decl := range f.Decls {
				calls, hasLabel := providerCallIn(decl)
				switch {
				case calls && hasLabel:
					labelled++
				case calls:
					unlabelled[rel+" "+declName(decl)] = true
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", base, err)
		}
	}
	return files, labelled, unlabelled
}

// providerCallIn says whether decl calls a model, and whether it sets a label.
func providerCallIn(decl ast.Decl) (calls, hasLabel bool) {
	ast.Inspect(decl, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			args, isCall := providerCalls[sel.Sel.Name]
			calls = calls || isCall && len(call.Args) == args
			hasLabel = hasLabel || sel.Sel.Name == "WithCallSite" || sel.Sel.Name == "WithDefaultCallSite"
		}
		return true
	})
	return calls, hasLabel
}

func declName(decl ast.Decl) string {
	if fn, ok := decl.(*ast.FuncDecl); ok {
		return fn.Name.Name
	}
	return "(package variable)"
}

func TestProviderCallIn_1795(t *testing.T) {
	for body, want := range map[string][2]bool{
		`p.Complete(ctx, msgs)`:                                        {true, false},
		`go func() { p.CompleteWithTools(ctx, msgs, tools) }()`:        {true, false},
		`p.Complete(chat.WithCallSite(ctx, "x"), msgs)`:                {true, true},
		`p.CompleteWithToolsStream(ctx, msgs, tools, func(string) {})`: {true, false},
		`report.Complete()`:                                            {false, false},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\nfunc f() {\n"+body+"\n}", 0)
		if err != nil {
			t.Fatal(err)
		}
		if calls, label := providerCallIn(f.Decls[0]); [2]bool{calls, label} != want {
			t.Errorf("%s: call %v, label %v; want %v", body, calls, label, want)
		}
	}
}
