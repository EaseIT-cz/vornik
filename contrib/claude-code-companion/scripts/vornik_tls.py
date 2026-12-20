"""vornik_tls: the TLS context the plugin's Python commands use (GitHub #1202).

Python's default context trusts the platform's store. A python.org macOS build
whose "Install Certificates" step never ran has an empty store, so every HTTPS
call fails with CERTIFICATE_VERIFY_FAILED, whatever server it reaches. This
helper keeps the default when it has a trust store, and otherwise loads one
from certifi or from a system bundle. Verification stays on in every case:
there is no unverified fallback.

Design: https://docs.vornik.io, F4.1 A,
amendment 2026-12-20.
"""

import os
import ssl

# System bundles, tried in order when Python's own store is empty.
SYSTEM_BUNDLES = (
    "/etc/ssl/cert.pem",                    # macOS, BSDs, Alpine
    "/etc/ssl/certs/ca-certificates.crt",   # Debian, Ubuntu, Arch
    "/etc/pki/tls/certs/ca-bundle.crt",     # Fedora, RHEL
    "/etc/ssl/ca-bundle.pem",               # openSUSE
)

NO_TRUST_STORE = (
    "this Python has no root certificates, so it cannot verify any HTTPS "
    "server. Run its 'Install Certificates' step (python.org builds on "
    "macOS), use another python3, or set SSL_CERT_FILE to a CA bundle "
    "such as /etc/ssl/cert.pem."
)


class NoTrustStore(Exception):
    """No trust store was found; verification would fail for every server."""


def _has_default_store(paths):
    if paths.cafile and os.path.isfile(paths.cafile):
        return True
    if paths.capath and os.path.isdir(paths.capath):
        try:
            return any(os.scandir(paths.capath))
        except OSError:
            return False
    return False


def _certifi_bundle():
    try:
        import certifi  # noqa: PLC0415  (optional; often absent)
    except ImportError:
        return None
    path = certifi.where()
    return path if os.path.isfile(path) else None


def context(default_paths=None, bundles=SYSTEM_BUNDLES, certifi_bundle=_certifi_bundle):
    """A verifying SSL context with a trust store, or NoTrustStore.

    The parameters are test seams: default_paths stands in for
    ssl.get_default_verify_paths(), bundles for the system list,
    certifi_bundle for the certifi lookup.
    """
    ctx = ssl.create_default_context()
    if os.environ.get("SSL_CERT_FILE") or os.environ.get("SSL_CERT_DIR"):
        return ctx  # the person chose a store; respect it as is
    paths = default_paths if default_paths is not None else ssl.get_default_verify_paths()
    if _has_default_store(paths):
        return ctx
    candidates = [certifi_bundle()] + list(bundles)
    for path in candidates:
        if path and os.path.isfile(path) and os.access(path, os.R_OK):
            ctx.load_verify_locations(cafile=path)
            return ctx
    raise NoTrustStore(NO_TRUST_STORE)
