#!/usr/bin/env bash
# vornik_tls_test.sh — the plugin's Python commands reach an HTTPS server when
# the Python they run on has no root certificates (GitHub #1202, found at
# production: a python.org 3.7 build on macOS failed every upload with
# CERTIFICATE_VERIFY_FAILED). Lower because: the production observation was
# the /rag-ingest command on a person's Mac; this test drives the shared
# helper against a real local TLS server, with the empty trust store
# simulated through the helper's seam.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap '[ -z "${srv:-}" ] || kill "$srv" 2>/dev/null || true; rm -rf "$tmp"' EXIT
command -v openssl >/dev/null || { echo "SKIP: openssl not installed"; exit 0; }

# A throwaway CA and a server certificate for 127.0.0.1.
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=vornik-tls-test-ca" \
	-addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" \
	-keyout "$tmp/ca.key" -out "$tmp/ca.pem" >/dev/null 2>&1
openssl req -newkey rsa:2048 -nodes -subj "/CN=127.0.0.1" \
	-keyout "$tmp/srv.key" -out "$tmp/srv.csr" >/dev/null 2>&1
# Python 3.13 and later verify strictly (VERIFY_X509_STRICT): the server
# certificate needs the standard extensions, the key identifier included.
printf 'subjectAltName=IP:127.0.0.1\nauthorityKeyIdentifier=keyid,issuer\nbasicConstraints=CA:FALSE\nkeyUsage=digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\n' > "$tmp/ext"
openssl x509 -req -in "$tmp/srv.csr" -CA "$tmp/ca.pem" -CAkey "$tmp/ca.key" -CAcreateserial \
	-days 1 -extfile "$tmp/ext" -out "$tmp/srv.pem" >/dev/null 2>&1

python3 - "$tmp" > "$tmp/port" <<'PY' &
import http.server, ssl, sys, os
d = sys.argv[1]
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(b"ok")
    def log_message(self, *a): pass
s = http.server.HTTPServer(("127.0.0.1", 0), H)
c = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); c.load_cert_chain(os.path.join(d, "srv.pem"), os.path.join(d, "srv.key"))
s.socket = c.wrap_socket(s.socket, server_side=True)
print(s.server_address[1], flush=True)
s.serve_forever()
PY
srv=$!
for _ in $(seq 1 50); do [ -s "$tmp/port" ] && break; sleep 0.1; done
port=$(cat "$tmp/port")

env -u SSL_CERT_FILE -u SSL_CERT_DIR python3 - "$here" "$tmp" "$port" <<'PY'
import os, ssl, sys, urllib.request
sys.path.insert(0, sys.argv[1])
import vornik_tls
d, port = sys.argv[2], sys.argv[3]
url = f"https://127.0.0.1:{port}/"
empty = ssl.DefaultVerifyPaths(cafile=None, capath=None, openssl_cafile_env="", openssl_cafile="",
                               openssl_capath_env="", openssl_capath="")
fail = 0
def check(name, ok):
    global fail
    fail |= not ok
    print(("ok   " if ok else "FAIL ") + name)

ctx = vornik_tls.context(default_paths=empty, bundles=[os.path.join(d, "ca.pem")], certifi_bundle=lambda: None)
check("an empty store falls back to a system bundle and the call verifies",
      urllib.request.urlopen(url, context=ctx, timeout=10).read() == b"ok")
check("verification stays on", ctx.verify_mode == ssl.CERT_REQUIRED and ctx.check_hostname)
ctx = vornik_tls.context(default_paths=empty, bundles=["/nonexistent"], certifi_bundle=lambda: os.path.join(d, "ca.pem"))
check("certifi is tried first", urllib.request.urlopen(url, context=ctx, timeout=10).read() == b"ok")
try:
    vornik_tls.context(default_paths=empty, bundles=["/nonexistent"], certifi_bundle=lambda: None)
    check("no store anywhere raises", False)
except vornik_tls.NoTrustStore as e:
    check("no store anywhere raises with the remedy", "SSL_CERT_FILE" in str(e))
os.environ["SSL_CERT_FILE"] = os.path.join(d, "ca.pem")
ctx = vornik_tls.context(default_paths=empty, bundles=[], certifi_bundle=lambda: None)
check("a set SSL_CERT_FILE is used as is", urllib.request.urlopen(url, context=ctx, timeout=10).read() == b"ok")
check("verification stays on with SSL_CERT_FILE set", ctx.verify_mode == ssl.CERT_REQUIRED and ctx.check_hostname)
sys.exit(fail)
PY

# The command check is source presence only: Python embedded in a command's
# markdown cannot be run here, so the helper's behaviour above is the real
# coverage.
fail=0
# /upload and /rag-ingest keep their Python in scripts/ (GitHub #1227).
for c in upload rag-ingest remember memory-correct; do
	f="$here/../commands/$c.md"
	case "$c" in upload) f="$here/upload_cmd.py" ;; rag-ingest) f="$here/rag_ingest_cmd.py" ;; esac
	if grep -q 'import vornik_tls' "$f" && grep -q 'context=_tls' "$f"; then echo "ok   /$c uses the shared TLS helper"; else echo "FAIL /$c does not use the shared TLS helper"; fail=1; fi
done
exit $fail
