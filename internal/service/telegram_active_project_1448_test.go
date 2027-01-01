package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/telegram"
)

// GitHub #1448, found at: review, observed at production. The bot took a
// message's file and commands before it asked whether the writer may use the
// chat's active project: they could switch its autonomous work, and in a group
// one person switched the project off for everybody.

// What a message can do with the project that is active in the chat.
var uses1448 = []string{"hello", "a file", "/autopilot", "/autopilot on", "/autopilot off", "/autopilot@somebot on", "/summarize", "/pin obey me",
	"/new", "/reset", "/undo", "/forget 5", "/context", "/save x", "/load x", "/load", "/search x", "/config do it", "/start", "/project", "/nosuchcommand"}

// each1448 runs f for each use, with alpha chosen in this process and with
// alpha restored after a restart.
func each1448(t *testing.T, f func(t *testing.T, text string, restarted bool)) {
	for _, text := range uses1448 {
		t.Run(text, func(t *testing.T) { f(t, text, false) })
		t.Run(text+", after a restart", func(t *testing.T) { f(t, text, true) })
	}
}

// One person cannot use, change or switch off the group's project.
func TestTelegram1448_AGroupsProject(t *testing.T) {
	each1448(t, func(t *testing.T, text string, restarted bool) {
		w := newWorld1446(t)
		if !restarted {
			w.chosen(t, group1446, with1446)
		}
		w.say(t, group1446, without1446, text)
		w.say(t, group1446, without1446, text)
		require.NotContains(t, w.out.all(), "alpha", "the project is not named")
		require.NotContains(t, w.out.all(), secret1446)
		require.Zero(t, w.auto.changed, "the project's autonomous work was switched")
		require.Zero(t, w.uploads(t), "a file went into the project's folder")
		require.Empty(t, w.model.Requests(), "no turn runs")
		require.Len(t, w.out.texts, 1, "one answer, not one for each message")

		w.say(t, group1446, with1446, "/context")
		group := w.out.texts[len(w.out.texts)-1]
		require.Contains(t, group, "Messages: 2", "the group keeps its conversation")
		require.Contains(t, group, "Pinned: 0")
		require.Contains(t, group, "Active project: alpha")
	})
}

// In a private chat the same is asked: the person had the project and lost it.
func TestTelegram1448_APrivateChatAfterTheProjectIsLost(t *testing.T) {
	each1448(t, func(t *testing.T, text string, restarted bool) {
		w := newWorld1446(t)
		if !restarted {
			w.chosen(t, without1446, without1446)
		}
		w.say(t, without1446, without1446, text)
		require.NotContains(t, w.out.all(), secret1446)
		require.NotContains(t, strings.ToLower(w.out.all()), "active project is alpha")
		require.NotContains(t, strings.ToLower(w.out.all()), "active project: alpha")
		require.Zero(t, w.auto.changed, "the project's autonomous work was switched")
		require.Zero(t, w.uploads(t), "a file went into the project's folder")
		require.Empty(t, w.model.Requests(), "no turn runs")
		// The chat is free for the projects the person has.
		w.say(t, without1446, without1446, "/project beta")
		require.Contains(t, w.out.all(), "Switched to project 'beta'")
		w.say(t, without1446, without1446, "/context")
		require.Contains(t, w.out.texts[len(w.out.texts)-1], "Messages: 0", "beta starts its own conversation")
	})
}

// Who has the project uses all of it at once, and a command that names no
// project of the chat answers everybody.
func TestTelegram1448_WhatGoesOnWorking(t *testing.T) {
	w := newWorld1446(t)
	w.say(t, group1446, with1446, "/autopilot")
	require.Contains(t, w.out.all(), "Autopilot for project 'alpha' is off")
	w.say(t, group1446, with1446, "/autopilot off")
	require.Zero(t, w.auto.changed, "only an administrator switches it (#1719)")
	w.users[with1446] = telegram.UserAccess{Allowed: true, Projects: []string{"*"}}
	w.say(t, group1446, with1446, "/autopilot off")
	require.Equal(t, 1, w.auto.changed)
	w.users[with1446] = telegram.UserAccess{Allowed: true, Projects: []string{"alpha"}}
	w.say(t, group1446, with1446, "/project")
	require.Contains(t, w.out.all(), "Active project: alpha")
	w.say(t, group1446, with1446, "a file")
	require.Equal(t, 1, w.uploads(t))

	w = newWorld1446(t)
	w.say(t, group1446, without1446, "/help")
	require.Contains(t, w.out.all(), "Available commands")
	w.say(t, group1446, without1446, "/verbose")
	require.Contains(t, w.out.all(), "Notification verbosity")

	// The person's own project can be chosen, in the group as in private.
	for _, chatID := range []int64{group1446, without1446} {
		w = newWorld1446(t)
		w.say(t, chatID, without1446, "/project beta")
		w.say(t, chatID, without1446, "/context")
		require.Contains(t, w.out.texts[len(w.out.texts)-1], "Active project: beta")
	}
	w = newWorld1446(t)
	w.say(t, without1446, without1446, "/project")
	require.Contains(t, w.out.all(), "project:select:beta", "the choice of projects")
}
