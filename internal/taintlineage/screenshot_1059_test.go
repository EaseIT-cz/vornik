package taintlineage

import "testing"

// GitHub #1059 (screenshot design §5, §8): a screenshot is page content, so a
// web_screenshot call taints its step like web_fetch does, with the URL as
// the reference; a screenshot of the agent's own page (a bundle) is still
// graded High, by the tool name.
func TestWebScreenshotIsExternalContent_1059(t *testing.T) {
	sev, ref := classifyTool("mcp__scraper__web_screenshot", `{"url":"https://example.com/pricing","mode":"full_page"}`)
	if sev != SeverityHigh || ref != "https://example.com/pricing" {
		t.Fatalf("web_screenshot of a URL: %v %q, want High with the URL", sev, ref)
	}
	sev, ref = classifyTool("mcp__scraper__web_screenshot", `{"path":"out/index.html"}`)
	if sev != SeverityHigh || ref != "mcp__scraper__web_screenshot" {
		t.Fatalf("web_screenshot of a workspace page: %v %q, want High by name", sev, ref)
	}
}
