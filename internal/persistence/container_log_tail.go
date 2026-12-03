package persistence

import "strings"

// ContainerLogDelimiter opens the container-log section the executor appends
// to a step error. It is the boundary between what the DAEMON concluded and
// what the CONTAINER printed; only the former is a machine contract, so every
// classifier cuts here first (permanent-failure design, amendment 2026-12-03,
// GitHub #980: the executor and the scheduler share this one cut).
const ContainerLogDelimiter = "\n\n--- Container Log ("

// ErrorBeforeLogTail returns msg with any appended container-log section
// removed, leaving only the daemon's own message.
func ErrorBeforeLogTail(msg string) string {
	if i := strings.Index(msg, ContainerLogDelimiter); i >= 0 {
		return msg[:i]
	}
	return msg
}
