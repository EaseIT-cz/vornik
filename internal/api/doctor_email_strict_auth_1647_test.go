package api

import (
	"strings"
	"testing"
)

func TestCheckEmailStrictAuth1647(t *testing.T) {
	h := &DoctorHandlers{}
	if c := h.checkEmailStrictAuth(); c.Status != "SKIPPED" {
		t.Errorf("not wired: %+v", c)
	}
	h.SetEmailStrictAuthUntrusted(func() []string { return nil })
	if c := h.checkEmailStrictAuth(); c.Status != "OK" {
		t.Errorf("none untrusted: %+v", c)
	}
	h.SetEmailStrictAuthUntrusted(func() []string { return []string{"shop", "blog"} })
	c := h.checkEmailStrictAuth()
	if c.Status != "WARNING" || !strings.Contains(c.Message, "shop") || !strings.Contains(c.Message, "blog") || !strings.Contains(c.Message, "trusted_auth_servers") {
		t.Errorf("untrusted strict: %+v", c)
	}
}
