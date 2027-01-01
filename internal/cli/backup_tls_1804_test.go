package cli

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
)

// pgFront1804 is the first exchange of a PostgreSQL server: it answers a
// request for TLS with yes (when it has a certificate) or no, and reports
// whether the client then went on to log in, and whether over TLS.
func pgFront1804(t *testing.T, cert *tls.Certificate) (*config.DatabaseConfig, func() (login, overTLS bool)) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	type seen struct{ login, tls bool }
	logins := make(chan seen, 8)
	serve := func(c net.Conn) {
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		hello := make([]byte, 8)
		overTLS := false
		for {
			if _, err := io.ReadFull(c, hello); err != nil {
				return
			}
			code := uint32(hello[4])<<24 | uint32(hello[5])<<16 | uint32(hello[6])<<8 | uint32(hello[7])
			switch {
			case code == 80877104: // GSSENCRequest
				_, _ = c.Write([]byte("N"))
			case code == 80877103 && cert != nil: // SSLRequest
				_, _ = c.Write([]byte("S"))
				tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{*cert}, NextProtos: []string{"postgresql"}, MinVersion: tls.VersionTLS12})
				if tc.Handshake() != nil {
					return
				}
				c, overTLS = tc, true
			case code == 80877103:
				_, _ = c.Write([]byte("N"))
			default: // the login, with the user and the database
				logins <- seen{true, overTLS}
				return
			}
		}
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	return &config.DatabaseConfig{Host: "127.0.0.1", Port: port, User: "u", Password: "p", Name: "d"}, func() (bool, bool) {
		select {
		case s := <-logins:
			return s.login, s.tls
		case <-time.After(200 * time.Millisecond):
			return false, false
		}
	}
}

// selfSigned1804 returns a certificate for 127.0.0.1 and the file that trusts it.
func selfSigned1804(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, file
}

// GitHub #1804, found at review on 2026-12-31: backup and restore started
// pg_dump and psql without database.sslmode. libpq then uses "prefer": no
// certificate is checked, and a server that says it has no TLS gets the login
// and the whole database in the clear. The real clients run here.
func TestBackupTLS1804_TheClientsKeepTheConfiguredMode(t *testing.T) {
	for _, tool := range []string{"pg_dump", "psql"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	cert, trusted := selfSigned1804(t)
	_, stranger := selfSigned1804(t)
	for name, tc := range map[string]struct {
		mode, env, roots string
		serverTLS        bool
		login, overTLS   bool
	}{
		"require, server without TLS":     {mode: "require"},
		"verify-full, server without TLS": {mode: "verify-full", roots: trusted},
		"require, any certificate":        {mode: "require", serverTLS: true, login: true, overTLS: true},
		// The daemon's driver trusts the system's store, so the clients must too:
		// libpq alone looks only in ~/.postgresql and would refuse.
		"verify-full, trusted by the system": {mode: "verify-full", roots: trusted, serverTLS: true, login: true, overTLS: true},
		"verify-ca, trusted by the system":   {mode: "verify-ca", roots: trusted, serverTLS: true, login: true, overTLS: true},
		"verify-full, unknown certificate":   {mode: "verify-full", roots: stranger, serverTLS: true},
		"disable, as before":                 {mode: "disable", login: true},
		"not set, as before":                 {login: true},
		"a stricter mode in the environment": {mode: "disable", env: "require"},
		"a weaker mode in the environment":   {mode: "require", env: "prefer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			for k, v := range map[string]string{"PGSSLROOTCERT": "", "PGSSLMODE": tc.env, "SSL_CERT_FILE": tc.roots} {
				t.Setenv(k, v) // restored after the test, also when unset here
				if v == "" {
					require.NoError(t, os.Unsetenv(k))
				}
			}
			var c *tls.Certificate
			if tc.serverTLS {
				c = &cert
			}
			check := func(client string, run func(db *config.DatabaseConfig) error) {
				db, seen := pgFront1804(t, c)
				db.SSLMode = tc.mode
				require.Error(t, run(db), "the server never lets anybody in")
				login, overTLS := seen()
				require.Equal(t, []bool{tc.login, tc.overTLS}, []bool{login, overTLS}, "%s: logged in, over TLS", client)
			}
			check("pg_dump", func(db *config.DatabaseConfig) error {
				return stageDatabaseDump(&config.Config{Database: *db}, t.TempDir(), false)
			})
			check("psql", func(db *config.DatabaseConfig) error {
				cmd := exec.Command("psql", "-h", db.Host, "-p", strconv.Itoa(db.Port), "-U", db.User, "-d", db.Name, "-c", "select 1")
				cmd.Env = pgClientEnv(db, os.DevNull)
				return cmd.Run()
			})
		})
	}
}
