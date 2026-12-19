package forge

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The customer line (GitHub #1180; tenets §9.8; github-app-channel design,
// amendment 2026-12-19): every issue opens with one plain-words line saying
// what the people who use Vornik get from the work.

// CustomerLinePrefix opens the line the grooming run writes.
const CustomerLinePrefix = "**For the customer:**"

// customerLineFormHeading is the heading the issue templates' field renders.
const customerLineFormHeading = "### For the customer"

// MaxCustomerLineRunes bounds the line; counted in runes, since a line may be
// in a language other than English.
const MaxCustomerLineRunes = 200

// ErrCustomerLinePresent reports that the issue already has a customer line,
// anywhere in its body. The run adds a line, never replaces one a person wrote.
var ErrCustomerLinePresent = errors.New("the issue already has a customer line")

// CustomerLiner optionally exposes the one body write the grooming run may
// make. The provider reads the full body itself (the gate's GetIssue clips
// it), refuses with ErrCustomerLinePresent, and otherwise writes the line, a
// blank line, then the body unchanged. notice is the EU AI Act Art 50
// publication notice the line carries inline (the line is AI-drafted); the
// 200-character and no-link rules apply to line, not to notice.
type CustomerLiner interface {
	PrependCustomerLine(ctx context.Context, repo string, number int, line, notice string) error
}

// HasCustomerLine reports whether any line of body starts with the prefix or
// the issue form's heading.
func HasCustomerLine(body string) bool {
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, CustomerLinePrefix) || strings.HasPrefix(l, customerLineFormHeading) {
			return true
		}
	}
	return false
}

// CustomerLineText is the line as written: the prefix, the line, and notice
// in italics on the same line when there is one. It is the AI-written part,
// the part a provider signs with the machine-readable mark.
func CustomerLineText(line, notice string) string {
	first := CustomerLinePrefix + " " + strings.TrimSpace(line)
	if n := strings.Join(strings.Fields(notice), " "); n != "" {
		first += " _(" + n + ")_"
	}
	return first
}

// WithCustomerLine is body with head (CustomerLineText, marked or not)
// written first and a blank line before the body, which is unchanged.
func WithCustomerLine(body, head string) string {
	return head + "\n\n" + body
}

var customerLineIssueRef = regexp.MustCompile(`#[0-9]`)

// ValidateCustomerLine refuses a line the run may not write: empty, more than
// one line, not UTF-8, over MaxCustomerLineRunes, or carrying @ (a mention),
// a backtick, a link (http://, https://, www.) or an issue reference (#<digit>).
func ValidateCustomerLine(line string) error {
	l := strings.TrimSpace(line)
	switch {
	case l == "":
		return errors.New("the customer line is empty")
	case !utf8.ValidString(l):
		return errors.New("the customer line is not UTF-8")
	case strings.ContainsAny(l, "\r\n"):
		return errors.New("the customer line must be one line")
	case utf8.RuneCountInString(l) > MaxCustomerLineRunes:
		return errors.New("the customer line is over 200 characters")
	case strings.ContainsAny(l, "@`"):
		return errors.New("the customer line may not contain @ or a backtick")
	case strings.Contains(strings.ToLower(l), "http://"), strings.Contains(strings.ToLower(l), "https://"), strings.Contains(strings.ToLower(l), "www."):
		return errors.New("the customer line may not contain a link")
	case customerLineIssueRef.MatchString(l):
		return errors.New("the customer line may not reference an issue")
	}
	return nil
}
