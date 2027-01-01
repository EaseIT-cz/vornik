package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// GitHub #1744 (security audit #1697, lane 09 F10): one address could take all
// 200 registrations of an hour, and every other new app got a 429 until the
// hour turned.

// registerFrom posts one registration from addr, past the per-second limit,
// which has its own test and would stop a loop here.
func (e *oauthEnv673) registerFrom(addr string) int {
	e.t.Helper()
	e.s.oauthLimits.once.Do(func() {}) // nil per-second limiters allow all
	req := httptest.NewRequest(http.MethodPost, oauthRegisterPath, strings.NewReader(`{"redirect_uris":["`+cb673+`"]}`))
	req.RemoteAddr = addr
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec.Code
}

func TestOAuthRegister1744_OneAddressLeavesRoomForOthers(t *testing.T) {
	for name, flood := range map[string]func(i int) string{
		"one IPv4 address":           func(int) string { return "203.0.113.7:4242" },
		"one IPv6 network of a host": func(i int) string { return fmt.Sprintf("[2001:db8:1:2::%x]:4242", i+1) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newOAuthEnv673(t)
			stored := 0
			for i := 0; i < oauthRegisterGlobalPerHour+20; i++ {
				switch code := e.registerFrom(flood(i)); code {
				case http.StatusCreated:
					stored++
				case http.StatusTooManyRequests:
				default:
					t.Fatalf("registration %d: %d", i, code)
				}
			}
			if stored != oauthRegisterAddressPerHour {
				t.Fatalf("one caller stored %d registrations in an hour, want %d", stored, oauthRegisterAddressPerHour)
			}
			for _, other := range []string{"198.51.100.9:4242", "[2001:db8:1:3::1]:4242"} {
				if code := e.registerFrom(other); code != http.StatusCreated {
					t.Fatalf("%s could not register beside the flood: %d", other, code)
				}
			}
		})
	}
}

func TestOAuthRegister1744_TheTableIsBoundedAndTheHourTurns(t *testing.T) {
	var l oauthLimiters
	now := time.Now()
	allowed := 0
	for i := 0; i < 5000; i++ {
		if _, ok := l.registrationAllowed(fmt.Sprintf("10.0.%d.%d", i/250, i%250), now); ok {
			allowed++
		}
	}
	if allowed != oauthRegisterGlobalPerHour || len(l.windowByAddress) != oauthRegisterGlobalPerHour {
		t.Fatalf("5000 addresses: %d allowed, %d in the table; want %d of each", allowed, len(l.windowByAddress), oauthRegisterGlobalPerHour)
	}
	if _, ok := l.registrationAllowed("10.0.0.1", now.Add(time.Hour)); !ok || len(l.windowByAddress) != 1 {
		t.Fatalf("after the hour the table holds %d addresses, want 1", len(l.windowByAddress))
	}
}

// A registration the store refused gives its place back, the address's too
// (GitHub #1021).
func TestOAuthRegister1744_AReleasedRegistrationIsNotCounted(t *testing.T) {
	var l oauthLimiters
	now := time.Now()
	for i := 0; i < oauthRegisterAddressPerHour*2; i++ {
		window, ok := l.registrationAllowed("192.0.2.1", now)
		if !ok {
			t.Fatalf("registration %d refused although every one before it was released", i)
		}
		l.registrationReleased("192.0.2.1", window)
	}
	if l.windowCount != 0 || len(l.windowByAddress) != 0 {
		t.Fatalf("after the releases: count %d, table %v", l.windowCount, l.windowByAddress)
	}
	// Released after the hour turned: the new hour's count is not touched.
	old, _ := l.registrationAllowed("192.0.2.1", now)
	l.registrationAllowed("192.0.2.1", now.Add(time.Hour))
	l.registrationReleased("192.0.2.1", old)
	if l.windowCount != 1 || l.windowByAddress["192.0.2.1"] != 1 {
		t.Fatalf("a late release took a place of the new hour: count %d, table %v", l.windowCount, l.windowByAddress)
	}
}
