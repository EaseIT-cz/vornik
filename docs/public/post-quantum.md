# Post-quantum readiness

**Last reviewed:** 4 December 2026, for Vornik 2026.12.2.

**In short:** Vornik's TLS connections and its one use of public-key
encryption already use a hybrid post-quantum key exchange. Its symmetric
cryptography needs no change. Its digital signatures are classical: most are
set by other parties' protocols, and the one Vornik chooses itself, on
AI-disclosure marks, can take a post-quantum algorithm without changing the
mark format. This page lists every use, what it covers and what it does not.

## Why this page exists

On 2 December 2026 the US Office of the National Cyber Director, NSA and CISA
issued a [joint statement](https://www.cisa.gov/news-events/news/joint-statement-recent-advances-cryptographic-and-cybersecurity-capabilities)
reporting that recent AI-driven discoveries affect some cryptography in use.
Their assessment is that these are not an immediate and widespread threat,
and they ask industry to move to post-quantum cryptography faster. The
statement names no algorithm. The common reading is to treat RSA and
elliptic-curve cryptography as the exposed class, and that is the reading
this page uses.

## What is post-quantum today

| Use | Algorithm | Notes |
|---|---|---|
| Every TLS connection Vornik makes or accepts, including outbound HTTPS and the PostgreSQL connection | `X25519MLKEM768` (hybrid: ML-KEM-768 with X25519), offered first | Go's default since Go 1.24; Vornik builds with Go 1.26 and never narrows the list. A test in the build fails if a change would switch it off. |
| Handing a rotated credential to a paired approver device | HPKE with `MLKEM768X25519`, HKDF-SHA256 and AES-256-GCM | Hybrid post-quantum public-key encryption. |

**The hybrid needs the other side.** A hybrid key exchange happens only when
the peer offers it too; otherwise the connection falls back to X25519. On 4
December 2026 a client built with Vornik's toolchain negotiated the hybrid
with Cloudflare, Google and Anthropic, and plain X25519 with GitHub. Your
model provider, your database server and the proxy in front of Vornik each
decide this for their side.

**The proxy in front of Vornik.** Most installs serve HTTPS through a reverse
proxy (the quickstart uses Caddy). That proxy's key exchange is the one
browsers and assistants see. Caddy releases built with Go 1.24 or later
offer the same hybrid by default; check the version you run, and check any
other proxy's documentation.

## What needs no change

- **Symmetric encryption:** the secret store seals with AES-256-GCM under keys
  derived with HKDF-SHA256.
- **Keys and tokens:** API keys, companion keys, agent keys, approver-device
  tokens and browser sessions are random secrets stored as SHA-256 hashes.
  No public-key cryptography is involved.
- **Webhook and request authentication:** HMAC-SHA256.

## What is classical, and why

| Use | Algorithm | Who sets it |
|---|---|---|
| AI-disclosure marks | Ed25519 | **Vornik** (see below) |
| Authenticating as a GitHub App | RS256 | GitHub's protocol |
| Web Push to approver devices | ES256 and ECDH P-256 | the Web Push standards (RFC 8291, 8292) |
| GitHub Actions ID tokens and OpenID sign-in | RS256 (the issuer's keys) | the token issuer |
| TLS certificates | RSA or ECDSA | the public certificate system and your certificate authority |
| Release packages (RPM, DEB) and the companion bundle's checksum file | OpenPGP signatures | Vornik, within OpenPGP, whose mainstream tools offer no post-quantum signature yet |

Vornik will follow each protocol as it adds a post-quantum option. It cannot
change these alone.

## AI-disclosure marks

Vornik signs a mark for AI-generated output with Ed25519 (see
[AI transparency](ai-transparency.md)). A mark names its signing key by id,
and the published key list at `/.well-known/vornik-ai-mark-keys` names each
key's algorithm (`alg`). Vornik's verifier picks the algorithm from the key,
not from an assumption, so a post-quantum key can join the list without
changing the mark format, and every mark signed so far keeps verifying.

Go's standard library has no public post-quantum signature yet. When it
offers ML-DSA, Vornik plans to add a key with that algorithm. Whether a mark
then carries two signatures, one classical and one post-quantum, will be
decided in that change. **New algorithms may appear in the key list**, so a
verifier should read `alg` rather than assume Ed25519.

## What this page does not claim

- No post-quantum protection for a connection whose peer does not offer the
  hybrid key exchange.
- No post-quantum certificates or signatures of any kind today.
- Container images are not signed. Pin them by digest, as the
  [security model](security-model.md) says.
- Nothing here covers data captured from a connection made before both sides
  supported the hybrid.
