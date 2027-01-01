package approverdevice

import (
	"strconv"
	"strings"

	"vornik.io/vornik/internal/brokergrants"
)

// A ?done= value is not free text: only this package writes it, from the
// fixed sets below. Rendering any other value puts a link's sentence on a
// page the approver trusts (GitHub #1735), so validate here, not in the
// templates. The forms are: a word, a count plus a word ("3 approved"),
// "forgot <n>" (the memory page's forget handlers), or a standing verb.
func doneFlash(rv string) string {
	switch rv {
	case "approved", "rejected", "allowed", "denied", "decided",
		"on", "off", "test", "stopped", "reaffirm":
		return rv
	}
	if parts := strings.Fields(rv); len(parts) == 2 {
		n, err := strconv.Atoi(parts[1])
		if err == nil && n >= 0 && parts[0] == "forgot" {
			return rv
		}
		n, err = strconv.Atoi(parts[0])
		if err == nil && n >= 0 {
			switch parts[1] {
			case "approved", "rejected", "dismissed", "retried", "acknowledged":
				return rv
			}
		}
	}
	if brokergrants.Verbs[rv] {
		return rv
	}
	return ""
}
