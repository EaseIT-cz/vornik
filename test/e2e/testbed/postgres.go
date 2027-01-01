//go:build e2e_http || e2e_ui

package testbed

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/postgres"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/testutil/testenv"
)

// The image and digest of the integration lane (.github/workflows/ci.yaml).
const postgresImage = "docker.io/pgvector/pgvector@sha256:e838cd233b5941791bc946b55c6bfc7daa2eaab344941e33345e734908a940d5"

// Not the integration lane's default pair, which the doctor refuses. The server
// listens on loopback and lives as long as its test.
const postgresUser, postgresPassword = "vornik_e2e", "an-example-password-of-the-testbed"

const postgresLabel = "vornik-e2e-testbed" // its value is the test process

// PostgresServer is one throwaway database server.
type PostgresServer struct {
	DSN  string
	port string
}

// Postgres starts an own empty server in a container for one test. The port
// is free and on loopback; the container goes with the test, or with the next
// run when this one was killed.
func Postgres(t testing.TB) *PostgresServer {
	t.Helper()
	podman := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("podman", args...)
		cmd.Env = testenv.Clean()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("podman %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, line := range strings.Split(podman("ps", "-a", "--filter", "label="+postgresLabel,
		"--format", "{{.Names}}"), "\n") { // the name holds the process id of its test
		id := strings.TrimSpace(line)
		var pid int
		if n, _ := fmt.Sscanf(id, "vornik-e2e-testbed-%d-", &pid); n == 1 && syscall.Kill(pid, 0) == syscall.ESRCH {
			podman("rm", "-f", "-v", id)
		}
	}
	name := fmt.Sprintf("vornik-e2e-testbed-%d-%d", os.Getpid(), time.Now().UnixNano())
	podman("run", "-d", "--name", name, "--label", fmt.Sprintf("%s=%d", postgresLabel, os.Getpid()),
		"-e", "POSTGRES_USER="+postgresUser, "-e", "POSTGRES_PASSWORD="+postgresPassword, "-e", "POSTGRES_DB=vornik",
		"-p", "127.0.0.1::5432", postgresImage,
		"-c", "fsync=off") // nothing here outlives the test; on a busy disk the first migration took over 2 minutes
	t.Cleanup(func() {
		rm := exec.Command("podman", "rm", "-f", "-v", name)
		rm.Env = testenv.Clean()
		if out, err := rm.CombinedOutput(); err != nil {
			t.Errorf("remove the database container %s: %v\n%s", name, err, out)
		}
	})
	Until(t, "the database", 2*time.Minute, func() string {
		// Over TCP: the image's first, temporary server answers on the socket only.
		cmd := exec.Command("podman", "exec", name, "pg_isready", "-h", "127.0.0.1", "-U", postgresUser)
		cmd.Env = testenv.Clean()
		if out, err := cmd.CombinedOutput(); err != nil {
			return err.Error() + " " + string(out)
		}
		return ""
	})
	var ports map[string][]struct{ HostPort string }
	if err := json.Unmarshal([]byte(podman("inspect", "--format", "{{json .NetworkSettings.Ports}}", name)), &ports); err != nil || len(ports["5432/tcp"]) == 0 {
		t.Fatalf("the database's port: %v %v", ports, err)
	}
	port := ports["5432/tcp"][0].HostPort
	return &PostgresServer{port: port, DSN: "host=127.0.0.1 port=" + port + " user=" + postgresUser + " password=" + postgresPassword + " dbname=vornik sslmode=disable"}
}

// Port is the server's port on 127.0.0.1.
func (p *PostgresServer) Port() string { return p.port }

// Pool is the configuration of the daemon's own pool on this server.
func (p *PostgresServer) Pool() postgres.Config {
	c := postgres.DefaultConfig()
	c.Host, c.Database, c.User, c.Password = "127.0.0.1", "vornik", postgresUser, postgresPassword
	c.Port, _ = strconv.Atoi(p.port)
	return c
}

// Config points a daemon's configuration (Options.Config) at this server
// instead of the SQLite file.
func (p *PostgresServer) Config(config string) string {
	before, after, ok := strings.Cut(config, "  driver: sqlite\n")
	_, after, ok2 := strings.Cut(after, "\n") // the line with the file's path
	if !ok || !ok2 {
		panic("testbed: the configuration has no SQLite section to replace")
	}
	return before + "  driver: postgres\n  host: 127.0.0.1\n  port: " + p.port +
		"\n  name: vornik\n  user: " + postgresUser + "\n  password: " + postgresPassword + "\n  sslmode: disable\n" + after
}

// UsePostgres says where this installation's database is, for SignIn.
func (w *World) UsePostgres(p *PostgresServer) { w.postgres = p }

// sessions is where the daemon keeps the console's sessions.
func (w *World) sessions(t testing.TB) persistence.UISessionRepository {
	t.Helper()
	if w.postgres == nil {
		return sqlite.NewUISessionRepository(w.DB(t))
	}
	db, err := sql.Open("postgres", w.postgres.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return postgres.NewUISessionRepository(db)
}
