package service

// GitHub #1440, point 4 (found at review, observed at production): the inbox's
// "Help me fix this" named no project. Vornik then took the chat for one about
// the installation, so a project's member got an empty page and a 404 on the
// first message. The test follows the link the real inbox page shows.

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/fixitdoctor"
)

var (
	helpLink1440 = regexp.MustCompile(`href="(/ui/fixit/failed_task/[^"]+)"`)
	hidden1440   = regexp.MustCompile(`<input type="hidden" name="(session_id|project)" value="([^"]*)"(?: form="fixit-message")?>`)
)

// sees1440 updates what the chat's form sends beside the message, as the browser
// does: an answer replaces only the inputs it carries.
func sees1440(form url.Values, page string) {
	for _, m := range hidden1440.FindAllStringSubmatch(page, -1) {
		form.Set(m[1], html.UnescapeString(m[2]))
	}
}

func TestFixIt1440_AMembersInboxLinkOpensAWorkingChat(t *testing.T) {
	w := newWorld1440(t, true)
	for _, page := range []string{"/ui/inbox", "/ui/tasks/" + task1440} {
		rec := w.get("member", page)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		m := helpLink1440.FindStringSubmatch(rec.Body.String())
		require.NotNil(t, m, "%s offers no help", page)
		link := html.UnescapeString(m[1])

		chat := w.get("member", link)
		require.Equal(t, http.StatusOK, chat.Code)
		env, err := json.Marshal(fixitdoctor.FixItEnvelope{Message: "First answer."})
		require.NoError(t, err)
		w.model.content = string(env)
		form := url.Values{}
		sees1440(form, chat.Body.String())
		send := func(message string) string {
			form.Set("message", message)
			rec := w.post(t, "member", strings.SplitN(link, "?", 2)[0]+"/message", form)
			require.Equal(t, http.StatusOK, rec.Code, "%s: %s", page, rec.Body.String())
			sees1440(form, rec.Body.String())
			return rec.Body.String()
		}
		require.Contains(t, send("why did it fail"), "First answer.")
		// The second message goes on with the same chat.
		require.Contains(t, send("and now what"), "why did it fail", "%s: the second message opened a new chat", page)
	}
}

// Without a project the page says what to do. It does not look the task up, so
// it tells nobody whether a task exists.
func TestFixIt1440_WithoutAProjectThePageSaysWhatToDo(t *testing.T) {
	w := newWorld1440(t, true)
	for path, want := range map[string]string{
		"/ui/fixit/failed_task/" + task1440: "This address does not say which project it is about. Open the task from Needs you and choose Help me fix this there.",
		"/ui/fixit/failed_task/no-such-one": "This address does not say which project it is about.",
		"/ui/fixit/red_integration/slack":   "Open the project&#39;s integrations and choose Help me fix this there.",
		"/ui/fixit/failed_reload/daemon":    "This repair chat is about the whole installation. Only an administrator can use it.",
	} {
		body := w.get("member", path).Body.String()
		require.Contains(t, body, want, path)
		require.NotContains(t, body, "<textarea", "%s: a form that cannot work", path)
		require.Contains(t, w.get("admin", path).Body.String(), "<textarea", path)
	}
}
