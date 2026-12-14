package api

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chat"
)

// GitHub #1037 (found 2026-12-06 in production: 78 listed models answered a
// bare 502 PROVIDER_ERROR whose cause was only in the daemon's log). A model
// the provider cannot serve here answers 404 MODEL_NOT_AVAILABLE with
// daemon-built text; the provider's own text never reaches the caller; the
// rate-limit class wins over it; a feature refusal stays PROVIDER_ERROR.
func TestProviderErrorReply_ModelNotAvailable_1037(t *testing.T) {
	notServed := &chat.GatewayError{Status: 400, Message: "ValidationException: The provided model identifier is invalid. secret-account-123"}
	status, code, msg := providerErrorReply(notServed)
	if status != http.StatusNotFound || code != "MODEL_NOT_AVAILABLE" {
		t.Fatalf("not served: %d %s", status, code)
	}
	if strings.Contains(msg, "secret-account-123") || strings.Contains(msg, "ValidationException") {
		t.Fatalf("provider text leaked into the reply: %q", msg)
	}
	if _, code, _ := providerErrorReply(errors.New("ValidationException: This action doesn't support the model that you provided")); code != "PROVIDER_ERROR" {
		t.Fatalf("a feature refusal must stay PROVIDER_ERROR, got %s", code)
	}
	limited := &chat.GatewayError{Status: 429, Message: "Too many requests; AccessDeniedException quota"}
	if status, _, _ := providerErrorReply(limited); status != http.StatusTooManyRequests {
		t.Fatalf("a rate limit that mentions access must keep 429, got %d", status)
	}
}
