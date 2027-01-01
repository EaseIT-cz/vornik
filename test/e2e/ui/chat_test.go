//go:build e2e_ui

package ui

import (
	"strings"
	"sync"
	"testing"

	"vornik.io/vornik/test/e2e/testbed"
)

// The answer grows on the page while the model still writes, and is there
// after a reload.
func TestChatStreams(t *testing.T) {
	const prompt, first, rest = "Tell me about the green bike", "Greenish", "costs 550 in the shop."
	goOn := make(chan struct{})
	finish := sync.OnceFunc(func() { close(goOn) })
	defer finish() // a turn that never ends would hold the model for the next test
	b := journey(t, testbed.Viewer, phone, testbed.Script{Marker: prompt, HoldStream: goOn, Final: first + " and light, it " + rest})
	b.visit("/ui/projects/" + testbed.Shop + "/chat")
	b.fill("[data-chat-input]", prompt)
	b.click("[data-chat-send]")
	b.sees(first)
	if got := js[string](b, `document.querySelector('#chat-thread').innerText`); strings.Contains(got, rest) {
		t.Fatalf("the whole answer is there while the model still writes it: %s", got)
	}
	finish()
	b.sees(rest)
	b.visit("/ui/projects/" + testbed.Shop + "/chat")
	b.sees(rest)
}
