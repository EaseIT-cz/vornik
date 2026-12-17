package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDeepResearchDecomposeShape locks in the deep-research + research-subtask
// shape (2026-07-11): a decomposed, long-running research path for the
// assistant, mirroring issue-fix. decompose (lead) delegates a SEQUENTIAL chain
// of research-subtask leaves, each writing a findings file to the shared
// workspace; on resume a writer synthesizes and a publisher shares. Guards
// against a regression to a monolithic single-researcher shape or a broken
// delegation pin.
func TestDeepResearchDecomposeShape(t *testing.T) {
	root := repoRootFromRegistryTest(t)

	parse := func(name string) *Workflow {
		t.Helper()
		path := filepath.Join(root, "configs", "workflows", name)
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		wf, err := ParseWorkflowMarkdown(content, path)
		if err != nil {
			t.Fatalf("ParseWorkflowMarkdown(%s): %v", name, err)
		}
		return wf
	}

	deep := parse("deep-research.md")
	if deep.Entrypoint != "decompose" {
		t.Errorf("deep-research entrypoint = %q; want decompose", deep.Entrypoint)
	}
	if !deep.ResumeAfterChildren {
		t.Errorf("deep-research resume_after_children = false; want true (else it won't resume after the subtask chain)")
	}
	dec, ok := deep.Steps["decompose"]
	if !ok {
		t.Fatalf("deep-research missing decompose step")
	}
	if dec.Role != "lead" || dec.OnSuccess != "synthesize" {
		t.Errorf("decompose role/on_success = %q/%q; want lead/synthesize", dec.Role, dec.OnSuccess)
	}
	if dec.DelegatedWorkflow != "research-subtask" {
		t.Errorf("decompose delegated_workflow = %q; want research-subtask (else subtasks fall back to the project default)", dec.DelegatedWorkflow)
	}
	syn, ok := deep.Steps["synthesize"]
	if !ok || syn.Role != "writer" {
		t.Fatalf("deep-research synthesize step missing or wrong role: %+v", syn)
	}
	// The report is the deliverable: the host-local publish tail left the
	// product (https://docs.vornik.io, Amendment 2026-11-28), so a new
	// install's deep research no longer ends FAILED for want of the service.
	if syn.OnSuccess != "done" {
		t.Errorf("synthesize on_success = %q; want done", syn.OnSuccess)
	}
	for id, st := range deep.Steps {
		if st.Role == "publisher" {
			t.Errorf("deep-research step %q runs on a publisher role, which no install ships", id)
		}
	}

	// The leaf: a single bounded researcher pass, no decomposition.
	sub := parse("research-subtask.md")
	if sub.Entrypoint != "research" {
		t.Errorf("research-subtask entrypoint = %q; want research", sub.Entrypoint)
	}
	r, ok := sub.Steps["research"]
	if !ok || r.Role != "researcher" {
		t.Fatalf("research-subtask research step missing or wrong role: %+v", r)
	}
	if r.OnFail != "failed" {
		t.Errorf("research-subtask research on_fail = %q; want failed (a failed subtask fails the chain)", r.OnFail)
	}
}

// TestDeepResearch_FetchFailureIsNotUnreadWhenReadElsewhere pins the GitHub
// #1096 rules. Incident: task_20261212102519_5102ed11c61ab0a2 read
// docs.vornik.io/compliance/ and /editions/ (both 200), then fetched three
// URLs it had built from the page titles (all 404), and the report said the
// pages "returned 404 (not read)". The researcher must fetch only URLs it
// found, must not take a 404 on a URL it built as evidence that a page is
// missing, and must check its own successful fetches before calling a page
// unread; the synthesis must reconcile the same way within and across
// findings files, because every child's findings file is staged into the
// synthesize step's artifacts/in/ (stage_child_artifacts).
// A prompt rule is what an LLM step can be held to, so the test pins the
// rule text rather than model behaviour: every instruction sentence of both
// rules (not the two headings, which only cite the issue), with whitespace
// collapsed so a re-wrap of the YAML block does not fail it but a dropped or
// reworded clause (the matching condition "same host, same title or subject"
// included) does.
func TestDeepResearch_FetchFailureIsNotUnreadWhenReadElsewhere(t *testing.T) {
	root := repoRootFromRegistryTest(t)
	prompt := func(file, step string) string {
		t.Helper()
		path := filepath.Join(root, "configs", "workflows", file)
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		wf, err := ParseWorkflowMarkdown(content, path)
		if err != nil {
			t.Fatalf("ParseWorkflowMarkdown(%s): %v", file, err)
		}
		st, ok := wf.Steps[step]
		if !ok {
			t.Fatalf("%s: no step %q", file, step)
		}
		return strings.Join(strings.Fields(st.Prompt), " ")
	}

	research := prompt("research-subtask.md", "research")
	for _, want := range []string{
		"Fetch only URLs you found: in a search result, as a link on a page you fetched, or in the site's `sitemap.xml` or `llms.txt`.",
		"Do not build a URL from a page title or a guessed path.",
		"A failed fetch (404 or other) of a URL you built is not evidence that the page is missing.",
		"Before you write that a page could not be read, check your own fetches in this task.",
		"If one returned that page (same host, same title or subject), it WAS read: cite that URL and leave the failed one out.",
		"Write that a page could not be read only when no fetch in this task returned it, and list the URLs you tried.",
	} {
		if !strings.Contains(research, want) {
			t.Errorf("research-subtask research prompt lacks %q (GitHub #1096)", want)
		}
	}

	synth := prompt("deep-research.md", "synthesize")
	for _, want := range []string{
		"A findings file may list a fetch that failed (404 or other) for a page that the same file, or another one, read and cites.",
		// The incident's reads and its 404s most likely sit in ONE
		// subtask's findings file, so the synthesis must reconcile within
		// a file, not only across files (round-1 review of #1096).
		"Check each listed failure against the pages read in ALL the files, the same file included:",
		// The matching condition decides whether a real gap is dropped
		// (round-2 review of #1096).
		"a fetch failure is not a gap when any findings file read the same page (same host, same title or subject); use what was read and leave the failure out.",
		"A failed fetch alone is not evidence that the page is missing:",
		// The consequence that changes the report's text.
		"where no file read a page, say what is not established and which URLs failed, not that the page does not exist.",
	} {
		if !strings.Contains(synth, want) {
			t.Errorf("deep-research synthesize prompt lacks %q (GitHub #1096)", want)
		}
	}
}
