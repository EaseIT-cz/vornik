package config

import (
	"fmt"
	"strings"
	"time"
)

// IdentityConfig is the CE identity core — user accounts, groups, channel
// bindings (Telegram, Slack, …) and key→account ownership. It is the
// Community half of the split the operator fixed on 2026-09-13: accounts and
// channel/key mapping ship in CE; federated login (OIDC/SSO providers under
// auth.providers) stays Enterprise. Design of record:
// https://docs.vornik.io §2,
// §4, §5 and the normative review amendments R1–R5.
//
// The block is deliberately small. Identity STORAGE is always present (the
// tables ship in both stores), and so are the resolver in the chat channels
// and key ownership.
type IdentityConfig struct {
	// Enabled is accepted and has no effect: the identity core always runs
	// (GitHub #1472).
	Enabled bool `yaml:"enabled" doc:"Has no effect today: accounts, link codes in chat and key ownership always work, whatever is set here."`

	// ChannelCompat selects how a chat sender that is NOT linked to an
	// account, or whose account lacks the access, is treated:
	//   strict  — refused; only redeeming a link code stays open.
	//   legacy  — a sender admitted by the channel's own allowlist
	//             (telegram.allowed_users, slack.sender_allowlist) keeps the
	//             ORDINARY-CHAT permissions of that list. Never opens the
	//             assistant door. Counted by
	//             vornik_auth_legacy_allowlist_grants_total so the cutover
	//             can be measured.
	// Unset is legacy (GitHub #1472): until 2027.1.0 the key was read by
	// nothing, so strict as the default would lock out, by an update, every
	// chat user who has not linked. It stays empty in memory: a value that
	// applyDefaults wrote here could be rendered back into a file.
	ChannelCompat string `yaml:"channel_compat" doc:"Chat senders on Telegram and Slack without a linked account, or whose account lacks access. legacy (the default when unset): the channel's own allowlist still admits them, for ordinary chat. strict: refused, also while the account store does not answer. Applied by a reload."`

	// LinkCodeTTL is how long a link code stays redeemable. The
	// table's schema (migration 90) was written for a 10-minute code; this
	// keeps that default and lets an operator tighten it.
	LinkCodeTTL string `yaml:"link_code_ttl" doc:"Lifetime of an account-link code: a duration from 1m to 1h (default 10m); a value outside is not refused, the nearest of the two is used and the daemon says so. Applied by a reload, to codes issued after it."`

	// LinkCodeRatePerHour is accepted and has no effect (GitHub #1472).
	// Redemption is bounded by chatauth.RedemptionLimiter.
	LinkCodeRatePerHour int `yaml:"link_code_rate_per_hour" doc:"Has no effect today. Redeeming a code is limited to 10 attempts in 10 minutes for each sender; issuing has no limit of its own."`
}

// Identity channel-compat modes.
const (
	IdentityCompatStrict = "strict"
	IdentityCompatLegacy = "legacy"

	IdentityDefaultLinkCodeTTL         = "10m"
	IdentityDefaultLinkCodeRatePerHour = 10

	// Bounds of link_code_ttl: a code must live long enough to be typed, and
	// it is an access grant that waits, so not for long. A value outside is
	// not refused: until 2027.1.0 any duration was accepted and ignored, and
	// an update must not stop such an installation from starting.
	IdentityMinLinkCodeTTL = time.Minute
	IdentityMaxLinkCodeTTL = time.Hour
)

// EffectiveLinkCodeTTL returns the link-code lifetime: the default for an empty
// or unparseable value, and the nearest bound for one outside the bounds.
func (c IdentityConfig) EffectiveLinkCodeTTL() time.Duration {
	d := parseDurationOr(strings.TrimSpace(c.LinkCodeTTL), 10*time.Minute)
	return min(max(d, IdentityMinLinkCodeTTL), IdentityMaxLinkCodeTTL)
}

// Warnings names the values that are not applied as they are written.
func (c IdentityConfig) Warnings() []string {
	v := strings.TrimSpace(c.LinkCodeTTL)
	d, err := time.ParseDuration(v)
	if err != nil || d == c.EffectiveLinkCodeTTL() {
		return nil
	}
	used := "1h"
	if d < IdentityMinLinkCodeTTL {
		used = "1m"
	}
	return []string{fmt.Sprintf("identity.link_code_ttl: %q is outside 1m to 1h, so %s is used", v, used)}
}

// EffectiveChannelCompat returns the compat mode; an empty value is legacy.
func (c IdentityConfig) EffectiveChannelCompat() string {
	if strings.TrimSpace(c.ChannelCompat) == "" {
		return IdentityCompatLegacy
	}
	return strings.ToLower(strings.TrimSpace(c.ChannelCompat))
}

// LegacyCompat reports whether the legacy allowlist compat mode is active.
func (c IdentityConfig) LegacyCompat() bool {
	return c.EffectiveChannelCompat() == IdentityCompatLegacy
}

// applyDefaults fills zero fields with the shipped defaults.
func (c *IdentityConfig) applyDefaults() {
	if strings.TrimSpace(c.LinkCodeTTL) == "" {
		c.LinkCodeTTL = IdentityDefaultLinkCodeTTL
	}
	if c.LinkCodeRatePerHour <= 0 {
		c.LinkCodeRatePerHour = IdentityDefaultLinkCodeRatePerHour
	}
}

// Validate checks the identity block. An empty block is valid (feature off).
func (c IdentityConfig) Validate() error {
	switch c.EffectiveChannelCompat() {
	case IdentityCompatStrict, IdentityCompatLegacy:
	default:
		return fmt.Errorf("identity.channel_compat: %q is not one of strict|legacy", c.ChannelCompat)
	}
	if v := strings.TrimSpace(c.LinkCodeTTL); v != "" {
		if _, err := time.ParseDuration(v); err != nil {
			return fmt.Errorf("identity.link_code_ttl: %w", err)
		}
	}
	if c.LinkCodeRatePerHour < 0 {
		return fmt.Errorf("identity.link_code_rate_per_hour: must be >= 0")
	}
	return nil
}
