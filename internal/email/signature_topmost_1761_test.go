package email

import (
	"context"
	"strings"
	"testing"
)

// GitHub #1761: a sender can write an Authentication-Results header with the
// trusted server's name. When the server leaves it in, it stands right below
// the server's own, and its pass must not count.
func TestStrict1761_OnlyTheServersOwnHeadersPass(t *testing.T) {
	const mx, forged = "mx.example.net; ", "mx.example.net; dmarc=pass header.from=customer.example"
	for _, tc := range []struct {
		name    string
		results []string // top first
		admit   bool
	}{
		{"a DMARC pass below the server's softfail", []string{mx + "spf=softfail smtp.mailfrom=x@attacker.example", forged}, false},
		{"a DKIM pass below the server's dkim=none", []string{mx + "dkim=none; spf=softfail", mx + "dkim=pass header.d=customer.example"}, false},
		{"below a result word we do not know", []string{mx + "dkim=unheard; spf=none", mx + "dkim=pass header.d=customer.example"}, false},
		{"below the server's two headers", []string{mx + "dmarc=none header.from=customer.example", mx + "spf=pass smtp.mailfrom=attacker.example", mx + "spf=pass smtp.mailfrom=customer.example"}, false},
		{"a new check in a header that repeats one", []string{mx + "spf=softfail", mx + "spf=softfail; dkim=pass header.d=customer.example"}, false},
		{"under the name of the other trusted server", []string{mx + "spf=softfail; dkim=none", "mx2.example.net; spf=pass smtp.mailfrom=customer.example"}, false},
		{"below another server's header", []string{mx + "spf=softfail", "relay.other.example; dkim=none", mx + "dkim=pass header.d=customer.example"}, false},

		{"OpenDMARC above SPF and OpenDKIM", []string{mx + "dmarc=pass (p=none dis=none) header.from=customer.example", mx + "spf=pass smtp.mailfrom=customer.example", mx + "dkim=pass header.d=customer.example"}, true},
		{"the same, no DMARC record", []string{mx + "dmarc=none header.from=customer.example", mx + "spf=softfail", mx + "dkim=pass header.d=customer.example"}, true},
		{"an SPF policy server above both", []string{mx + "spf=softfail", mx + "dmarc=pass header.from=customer.example", mx + "dkim=pass header.d=customer.example"}, true},
		{"an ARC result on top", []string{mx + "arc=none", mx + "dmarc=pass header.from=customer.example"}, true},
		{"two signatures in one header", []string{mx + "dkim=pass header.d=sendservice.example; dkim=pass header.d=customer.example"}, true},
		{"an internal hop that is not trusted on top", []string{"inner.example.net; spf=softfail", mx + "spf=pass smtp.mailfrom=customer.example"}, true},
		{"a genuine pass above an older one", []string{mx + "spf=softfail; dkim=pass header.d=customer.example", mx + "dkim=pass header.d=customer.example"}, true},

		{"an explicit failure below counts", []string{mx + "dmarc=pass header.from=customer.example", mx + "spf=softfail", mx + "spf=fail"}, false},
		{"a DMARC failure below counts", []string{mx + "dkim=pass header.d=customer.example", mx + "dkim=none; dmarc=fail"}, false},
	} {
		raw := "Received: from x by mx.example.net\r\nAuthentication-Results: " + strings.Join(tc.results, "\r\nAuthentication-Results: ") +
			"\r\nFrom: boss@customer.example\r\n\r\nPay."
		msg, err := ParseRFC5322([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		v := HeaderAuthVerifier{Policy: AuthPolicyStrict, TrustedServerIDs: []string{"mx.example.net", "mx2.example.net"}}
		if err := v.Verify(context.Background(), msg); (err == nil) != tc.admit {
			t.Errorf("%s: %v, want admitted = %v", tc.name, err, tc.admit)
		}
	}
}
