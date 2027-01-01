package cli

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/archiveutil"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/postgres"
)

var (
	backupOut            string
	restoreIn            string
	restoreForce         bool
	restoreAllowNonEmpty bool
	restoreClean         bool
	backupRestorable     bool
	backupExport         bool
	backupScheduled      bool
)

var backupCmd = &cobra.Command{
	Use:   "backup",
	Short: "Create a one-file archive of the vornik deployment",
	Long: `Create a tarball containing:
  - pg_dump of the database
  - the artifacts directory
  - the project workspaces directory (per-project git repos)
  - a snapshot of the main config file + configs/ directory

It does not contain the secrets/ directory. For a restore on another host
add --restorable: without the key in secrets/ the stored credentials do not
open there.

Output path defaults to ./vornik-backup-YYYYMMDD-HHMMSS.tgz. The archive
appears there only when it is complete.

Requires: PostgreSQL (not SQLite), and pg_dump on PATH with credentials resolved from config.
The pg_dump major version must be at least the PostgreSQL server major version.

Examples:
  vornikctl backup
  vornikctl backup --out /backups/daily.tgz
`,
	RunE: runBackup,
}

var restoreCmd = &cobra.Command{
	Use:   "restore",
	Short: "Restore a vornik deployment from a backup archive",
	Long: `Restore the database, artifacts directory, project workspaces and,
from a --restorable archive, the secrets/ directory. The archived config
file and configs/ are not applied. The daemon MUST NOT be running. Refuses to
run unless --force is set.

Requires psql on PATH, version 13.22, 14.19, 15.14, 16.10, 17.6 or later. An
older psql would run shell commands that somebody put into the archive, so it
is refused and nothing changes.

An archive that is damaged or comes from a newer version is refused, and
nothing changes. So is one whose dump runs a program on the database server or
adds an extension that vornik does not use and the database does not have. The
archive's SQL runs with the rights of the daemon's database role: when that is a
superuser, restore warns, and you should trust the archive's maker.

Two safety gates run before the restore proceeds:
  1. Schema-presence gate (B-8): if the target already carries a
     vornik-owned schema (migrations rows OR canonical PG types like
     artifact_class), the restore is refused. Override with --clean
     (drops vornik's objects, keeping the schema and its extensions,
     in the restore's own transaction: a failed restore changes
     nothing) or --allow-non-empty (proceeds anyway, usually fails on
     CREATE TYPE collisions).
  2. Row-count gate: refuses targets with non-empty projects/tasks
     tables. Override with --allow-non-empty.

Examples:
  # Fresh target — no vornik schema yet
  vornikctl restore --from vornik-backup-20260501-040000.tgz --force

  # Daemon already migrated the target; wipe + restore
  vornikctl restore --from <archive> --force --clean

  # Explicitly accept collisions (rarely useful)
  vornikctl restore --from <archive> --force --allow-non-empty

See https://docs.vornik.io "Backup and Restore" for the full matrix.
`,
	RunE: runRestore,
}

func init() {
	backupCmd.Flags().StringVar(&backupOut, "out", "", "output archive path (default auto-generated)")
	backupCmd.Flags().BoolVar(&backupScheduled, "scheduled", false, "what the installer's daily timer runs: a restorable vornik-scheduled-<UTC>.tgz in retention.backup_dir, checked before it is kept; the oldest beyond retention.backup_keep are pruned, and only vornik-scheduled-* archives ever are")
	restoreCmd.Flags().StringVar(&restoreIn, "from", "", "archive path (required)")
	restoreCmd.Flags().BoolVar(&restoreForce, "force", false, "required — confirms the daemon is stopped and the DB can be overwritten")
	restoreCmd.Flags().BoolVar(&restoreAllowNonEmpty, "allow-non-empty", false, "permit restore into a DB with existing project/task rows")
	backupCmd.Flags().BoolVar(&backupRestorable, "restorable", false, "also include the secrets/ directory beside the config file (the secret store's key, the env files), so the archive restores on another host; the archive is then as sensitive as those secrets")
	backupCmd.Flags().BoolVar(&backupExport, "export", false, "the owner export: no secrets/, the config redacted, and the rows of every secret-material table (keys, tokens, sessions) left out of the dump; restores to an instance whose secrets are set up again")
	restoreCmd.Flags().BoolVar(&restoreClean, "clean", false, "drop vornik's objects (not the schema or its extensions) in the restore's own transaction — a failed restore changes nothing")
	_ = restoreCmd.MarkFlagRequired("from")
	rootCmd.AddCommand(backupCmd)
	rootCmd.AddCommand(restoreCmd)
}

func runBackup(cmd *cobra.Command, args []string) error {
	if backupExport && backupRestorable {
		return errors.New("--export and --restorable refuse each other: an export leaves the secrets out, a restorable backup adds them")
	}
	cfg, configPath, err := loadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if backupScheduled {
		if backupOut != "" || backupExport || backupRestorable {
			return errors.New("--scheduled sets its own output and is always restorable: drop --out, --export and --restorable")
		}
		return runScheduledBackup(cmd.OutOrStdout(), cfg, configPath, time.Now())
	}

	outPath := backupOut
	if outPath == "" {
		outPath = fmt.Sprintf("vornik-backup-%s.tgz", time.Now().Format("20060102-150405"))
	}

	return writeBackupArchive(cfg, configPath, outPath, "", backupRestorable, backupExport)
}

// writeBackupArchive stages the database dump, artifacts, workspaces and
// config under stagingParent (empty = TMPDIR) and writes the archive to
// outPath (0600). restorable adds the secrets/ directory; export writes the
// owner export instead. Shared by the plain command and --scheduled (#1203).
func writeBackupArchive(cfg *config.Config, configPath, outPath, stagingParent string, restorable, export bool) error {
	if err := refuseSQLite(&cfg.Database); err != nil {
		return err
	}
	// The archive grows beside its place and is renamed at the end, so that a
	// failure leaves nothing that looks like a backup, and an older one of the
	// same name stays (#1381). It is 0600 before a byte is written: it holds
	// the database (#581 D4). Made first, so that a folder without the right
	// to write is refused before an hour's dump.
	partial := outPath + ".partial"
	early, err := archiveutil.CreatePrivate(partial)
	if err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	_ = early.Close()
	defer func() { _ = os.Remove(partial) }()

	// Stage everything into a temp dir, then tar it up. pg_dump goes in
	// first because it's the most likely to fail (missing tool, bad creds)
	// and we want to fail fast before touching anything else.
	staging, err := os.MkdirTemp(stagingParent, "vornik-backup-*")
	if err != nil {
		return fmt.Errorf("create staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }()

	if err := stageDatabaseDump(cfg, staging, export); err != nil { // 1
		return err
	}
	if cfg.Storage.ArtifactsPath == "" && cfg.Storage.Backend != "s3" {
		fmt.Printf(folderNotNamed, "artifacts", "storage.artifacts_path")
	}
	if err := stageArtifacts(cfg.Storage.ArtifactsPath, configPath, staging); err != nil { // 2
		return err
	}
	if err := stageWorkspaces(cfg.Runtime.ProjectWorkspacePath, configPath, staging, export); err != nil { // 3
		return err
	}
	if err := stageConfig(configPath, staging, export); err != nil { // 4
		return err
	}

	// 4b. --restorable (GitHub #581 D4): secrets/, at 0600, so the sealed
	// secrets open on a replacement host.
	if restorable {
		if configPath == "" {
			return errors.New("--restorable: no config file path, so no secrets/ directory beside it")
		}
		n, err := stageSecrets(secretsDirFor(configPath), staging)
		if err != nil {
			return err
		}
		fmt.Printf("✔ %d secret file(s) added from %s: this archive is as sensitive as those secrets\n", n, secretsDirFor(configPath))
	} else if !export {
		fmt.Println("  (not in this archive: the secrets/ directory. Without its store.key the stored credentials do not open on another machine; --restorable adds it)")
	}

	// 5. Marker file so restore can validate it's a real vornik archive. Its
	// second line lets a restore move the files' recorded paths.
	if err := os.WriteFile(filepath.Join(staging, "VORNIK_BACKUP"),
		[]byte("vornik-backup-v1\n"+markerArtifactsPath+cfg.Storage.ArtifactsPath+"\n"), 0o644); err != nil {
		return err
	}

	// 6. tar.gz the staging dir.
	if err := tarGzDir(staging, partial); err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	if err := os.Rename(partial, outPath); err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	fmt.Printf("\nbackup written: %s (%d bytes)\n", outPath, fileSize(outPath))
	return nil
}

// refuseSQLite: backup and restore run pg_dump and psql. On SQLite the
// server settings hold their defaults, so without this the commands went to
// whatever PostgreSQL listens on localhost (#1381).
func refuseSQLite(db *config.DatabaseConfig) error {
	if db.Driver != "sqlite" {
		return nil
	}
	return fmt.Errorf("vornikctl backup and restore work with PostgreSQL only, and this installation uses SQLite (%s); "+
		"to back it up, stop the daemon and copy that file with any -wal and -shm file beside it, the artifacts and workspaces folders, "+
		"and the configuration folder with secrets/", db.Path)
}

// stageDatabaseDump runs pg_dump into staging/db.sql; for an export it leaves
// out the excluded tables' data and scrubs the dump by value.
func stageDatabaseDump(cfg *config.Config, staging string, export bool) error {
	dumpPath := filepath.Join(staging, "db.sql")
	// Use a short-lived 0600 .pgpass file instead of PGPASSWORD in the env:
	// PGPASSWORD leaks into /proc/<pid>/environ where any process running as
	// the same user can read it, and into ps output on some platforms.
	pgpassPath, cleanup, err := writePGPassFile(&cfg.Database)
	if err != nil {
		return fmt.Errorf("write pgpass: %w", err)
	}
	defer cleanup()
	pgEnv := pgClientEnv(&cfg.Database, pgpassPath)
	pgArgs := []string{
		"-h", cfg.Database.Host,
		"-p", fmt.Sprint(cfg.Database.Port),
		"-U", cfg.Database.User,
		"-d", cfg.Database.Name,
		"--no-owner", "--no-privileges",
		"-f", dumpPath,
	}
	if export {
		pgArgs = append(pgArgs, exportExcludeTableData()...)
	}
	pgCmd := exec.Command("pg_dump", pgArgs...)
	pgCmd.Env = pgEnv
	if out, err := pgCmd.CombinedOutput(); err != nil {
		return pgDumpError(err, out)
	}
	fmt.Printf("✔ database dumped (%d bytes)\n", fileSize(dumpPath))
	if export {
		n, err := scrubDumpFile(dumpPath)
		if err != nil {
			return fmt.Errorf("scrub the dump: %w", err)
		}
		fmt.Printf("✔ dump scrubbed by value: %d line(s) changed\n", n)
	}
	return nil
}

// pgDumpError names the fix for a client/server version mismatch.
func pgDumpError(err error, out []byte) error {
	if strings.Contains(string(out), "aborting because of server version mismatch") {
		hint := "Install a matching or newer PostgreSQL client and put its pg_dump first on PATH."
		// PostgreSQL reports `server version: 16.15 (...)`; never use
		// the adjacent pg_dump version as the required package version.
		if version := regexp.MustCompile(`server version: ([1-9][0-9]*)\.`).FindSubmatch(out); len(version) > 1 {
			hint += fmt.Sprintf(" On Debian/Ubuntu, install postgresql-client-%s (the PostgreSQL apt repository may be required).", version[1])
		}
		return fmt.Errorf("pg_dump failed: %w\n%s\n%s", err, out, hint)
	}
	return fmt.Errorf("pg_dump failed: %w\n%s", err, out)
}

// folderNotNamed: the daemon's service may set VORNIK_DATA_DIR where this shell
// does not. A package install from before 2026.12.7 has no workspace path in its
// config, and its backup left the workspaces out without a word.
const folderNotNamed = "  WARNING: NOT in this archive: the %s. Neither %s in the config nor VORNIK_DATA_DIR in this shell names the folder. " +
	"If the daemon has one (the Enterprise package: /var/lib/vornik), set the key and make the backup again\n"

// stageArtifacts copies the artifacts directory, when it exists (a fresh
// deployment may have none).
func stageArtifacts(src, configPath, staging string) error {
	if src == "" {
		return nil
	}
	if info, err := os.Stat(src); err != nil || !info.IsDir() {
		fmt.Printf("  (skipping artifacts: %s not found)\n", src)
		return nil
	}
	if err := copyDataFolder(src, configPath, filepath.Join(staging, "artifacts")); err != nil {
		return fmt.Errorf("copy artifacts: %w", err)
	}
	fmt.Printf("✔ artifacts copied from %s\n", src)
	return nil
}

// stageWorkspaces copies the project workspaces directory, when it exists;
// an export leaves workspace credentials out.
func stageWorkspaces(src, configPath, staging string, export bool) error {
	if src == "" {
		fmt.Printf(folderNotNamed, "project workspaces", "runtime.project_workspace_path")
		return nil
	}
	if info, err := os.Stat(src); err != nil || !info.IsDir() {
		fmt.Printf("  (skipping project workspaces: %s not found)\n", src)
		return nil
	}
	dst := filepath.Join(staging, "workspaces")
	if err := copyDataFolder(src, configPath, dst); err != nil {
		return fmt.Errorf("copy project workspaces: %w", err)
	}
	fmt.Printf("✔ project workspaces copied from %s\n", src)
	if !export {
		return nil
	}
	removed, rewritten, err := scrubWorkspaceCredentials(dst)
	if err != nil {
		return fmt.Errorf("scrub workspace credentials: %w", err)
	}
	fmt.Printf("✔ workspace credentials left out: %d file(s) removed, %d git remote config(s) stripped of userinfo\n", removed, rewritten)
	return nil
}

// stageConfig snapshots the main config file and its configs/ tree; for an
// export, redacted (#581 D5).
func stageConfig(configPath, staging string, export bool) error {
	if configPath == "" {
		return nil
	}
	if export {
		return stageExportConfig(configPath, staging)
	}
	if err := copyFile(configPath, filepath.Join(staging, "config.yaml")); err != nil {
		return fmt.Errorf("copy config: %w", err)
	}
	fmt.Printf("✔ config file copied\n")
	if dir := resolveConfigsDir(configPath); dir != "" {
		if err := copyDir(dir, filepath.Join(staging, "configs")); err != nil {
			return fmt.Errorf("copy configs dir: %w", err)
		}
		fmt.Printf("✔ configs dir copied from %s\n", dir)
	}
	return nil
}

func runRestore(cmd *cobra.Command, args []string) error {
	if !restoreForce {
		return fmt.Errorf("--force is required. stop the vornik daemon and confirm you want to overwrite the target database")
	}
	cfg, configPath, err := loadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if err := refuseSQLite(&cfg.Database); err != nil {
		return err
	}

	// B-8: schema-presence guard. The fresh-install path
	// (`make infra-create` → `vornik starts` → migrations run →
	// operator runs `vornikctl restore`) leaves the target with a
	// full migration-applied schema but ZERO business rows. The
	// row-count gate below (projects / tasks) passes, then psql
	// hits `CREATE TYPE artifact_class already exists` ~line 74 of
	// the dump and dies, leaving a half-restored target. The
	// schema-presence probe closes that gap.
	//
	// Three behaviours:
	//   - --clean: drop the public schema first, then proceed. The
	//     documented "wipe + restore" path for the fresh-install
	//     failure mode.
	//   - --allow-non-empty: explicit operator override. Restore
	//     proceeds even with schema loaded; psql still likely
	//     errors but the operator chose to try.
	//   - neither: refuse with a clear error naming both recovery
	//     paths.
	//
	// --clean drops nothing here. It runs as cleanTargetSQL inside the
	// replay's own transaction below, so a replay that fails leaves the
	// target as it was (GitHub #864: a separate, committed drop emptied the
	// database whenever the replay then failed).
	if !restoreClean && !restoreAllowNonEmpty {
		if err := checkTargetSchemaAbsent(&cfg.Database); err != nil {
			return fmt.Errorf("%w\n\nrecovery paths:\n"+
				"  - re-run with --clean to drop + recreate the schema, OR\n"+
				"  - manually `DROP SCHEMA public CASCADE; CREATE SCHEMA public AUTHORIZATION %s;`, OR\n"+
				"  - re-run with --allow-non-empty if the schema came from the same vornik version\n"+
				"    (will likely still fail on CREATE TYPE collisions — see https://docs.vornik.io)",
				err, cfg.Database.User)
		}
	}

	// Non-empty-target guard: refuse to overwrite a populated DB
	// unless --allow-non-empty is set. The old behaviour was that
	// psql -f would happily clobber existing tables; an operator
	// running `vornikctl restore --force` against the wrong DB had
	// no safety net. Now we count rows in projects + tasks; either
	// > 0 trips the guard. (Migrations / schema_version are
	// expected; we don't probe them.)
	//
	// Skipped with --clean: the clean empties these tables in the replay's
	// own transaction.
	if !restoreAllowNonEmpty && !restoreClean {
		if err := checkTargetEmpty(&cfg.Database); err != nil {
			return fmt.Errorf("%w (pass --allow-non-empty to override)", err)
		}
	}

	staging, err := os.MkdirTemp("", "vornik-restore-*")
	if err != nil {
		return fmt.Errorf("create staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }()

	if err := untarGz(restoreIn, staging); err != nil {
		return fmt.Errorf("extract archive (nothing was changed): %w", err)
	}
	if _, err := os.Stat(filepath.Join(staging, "VORNIK_BACKUP")); err != nil {
		return fmt.Errorf("not a vornik backup archive (missing VORNIK_BACKUP marker)")
	}
	// Before the database, which commits first: a restore that stopped here
	// afterwards left a new database without the key to its credentials (#1381).
	secretsSrc := filepath.Join(staging, "secrets")
	hasSecrets := false
	if info, err := os.Stat(secretsSrc); err == nil && info.IsDir() {
		hasSecrets = true
		if configPath == "" {
			return errors.New("restore secrets (nothing was changed): no config file path, so no secrets/ directory to restore into")
		}
		root, err := openSecretsRoot(secretsDirFor(configPath))
		if err != nil {
			return fmt.Errorf("restore secrets (nothing was changed): %w. The installer makes it, on a managed machine provision; install first, or create it with mode 0700, then restore", err)
		}
		_ = root.Close()
	}

	// Before the database too: a folder that root must not write to.
	artifactsSrc, workspacesSrc := filepath.Join(staging, "artifacts"), filepath.Join(staging, "workspaces")
	artifacts, err := restoreTarget(artifactsSrc, cfg.Storage.ArtifactsPath, configPath)
	if err != nil {
		return fmt.Errorf("restore artifacts (nothing was changed): %w", err)
	}
	defer artifacts.close()
	workspaces, err := restoreTarget(workspacesSrc, cfg.Runtime.ProjectWorkspacePath, configPath)
	if err != nil {
		return fmt.Errorf("restore project workspaces (nothing was changed): %w", err)
	}
	defer workspaces.close()

	// Restore the database with psql in a single transaction so a
	// mid-restore failure leaves the target consistent (--set
	// ON_ERROR_STOP=on aborts on the first error; -1 wraps the
	// whole file in BEGIN/COMMIT). Atomicity goal from
	// saas-readiness §3.13.
	//
	// With --clean the transaction runs cleanTargetSQL first, so the clean
	// and the replay commit together or not at all (GitHub #864).
	replayPath := filepath.Join(staging, "db.restore.sql")
	newest, err := writeRestoreDump(filepath.Join(staging, "db.sql"), replayPath)
	if err != nil {
		return err
	}
	// The daemon refuses a schema newer than itself, so this archive would
	// replace a working database with one that nothing here can open (#1381).
	known := 0
	for _, m := range persistence.DefaultMigrations {
		known = max(known, m.Version)
	}
	if newest > known {
		return fmt.Errorf("the archive comes from a newer version of Vornik: its database has migration %d and this version knows up to %d. "+
			"Nothing was changed; install that version or a later one, then restore", newest, known)
	}
	superuser, extensions, err := restoreRole(&cfg.Database)
	if err != nil {
		return fmt.Errorf("%w (nothing was changed)", err)
	}
	warnSuperuser(os.Stdout, superuser, cfg.Database.User)
	if err := checkDumpStatements(filepath.Join(staging, "db.sql"), extensions); err != nil {
		return err
	}
	fmt.Println("✔ archive validated")
	pgpassPath, cleanup, err := writePGPassFile(&cfg.Database)
	if err != nil {
		return fmt.Errorf("write pgpass: %w", err)
	}
	defer cleanup()
	pgEnv := pgClientEnv(&cfg.Database, pgpassPath)
	pgArgs := []string{
		"-h", cfg.Database.Host,
		"-p", fmt.Sprint(cfg.Database.Port),
		"-U", cfg.Database.User,
		"-d", cfg.Database.Name,
		"--no-psqlrc",
		"--single-transaction",
		"--set", "ON_ERROR_STOP=on",
	}
	// The archive's SQL is data that others can have written, and psql runs
	// shell commands that it finds in a file. So the first file puts psql into
	// its restricted mode, under a key that nothing in the archive can know;
	// psql then refuses every command of its own until it ends (GitHub #1410).
	// A psql without that mode refuses this file, before anything changed.
	restrictPath := filepath.Join(staging, "restrict.sql")
	if err := os.WriteFile(restrictPath, []byte(`\restrict `+rand.Text()+"\n"), 0o600); err != nil {
		return fmt.Errorf("write the restricted mode's file: %w", err)
	}
	pgArgs = append(pgArgs, "-f", restrictPath)
	if restoreClean {
		cleanPath := filepath.Join(staging, "clean.sql")
		if err := os.WriteFile(cleanPath, []byte(cleanTargetSQL), 0o600); err != nil {
			return fmt.Errorf("write the clean step: %w", err)
		}
		pgArgs = append(pgArgs, "-f", cleanPath)
	}
	pgArgs = append(pgArgs, "-f", replayPath)
	movedFrom := archivedArtifactsPath(staging)
	if movedFrom != "" && cfg.Storage.ArtifactsPath != "" && movedFrom != filepath.Clean(cfg.Storage.ArtifactsPath) {
		movePath := filepath.Join(staging, "move.sql")
		if err := os.WriteFile(movePath, []byte(moveArtifactsSQL(movedFrom, filepath.Clean(cfg.Storage.ArtifactsPath))), 0o600); err != nil {
			return fmt.Errorf("write the step that moves the files' paths: %w", err)
		}
		pgArgs = append(pgArgs, "-f", movePath)
	} else {
		movedFrom = ""
	}
	pgCmd := exec.Command("psql", pgArgs...)
	pgCmd.Env = pgEnv
	if out, err := pgCmd.CombinedOutput(); err != nil {
		hint := ""
		if strings.Contains(string(out), `invalid command \restrict`) {
			hint = "\nthis psql has no restricted mode, and without it a dump can run shell commands on this machine: " +
				"update the PostgreSQL client to 13.22, 14.19, 15.14, 16.10, 17.6 or later, then restore again"
		}
		if strings.Contains(string(out), "backslash commands are restricted") || strings.Contains(string(out), `\unrestrict: `) {
			hint = "\nthe archive's dump holds a psql command, which pg_dump does not write there: do not trust this archive before you know where it comes from"
		}
		if strings.Contains(string(out), "permission denied to create extension") {
			hint = "\nthe database has lost an extension the dump needs, and only a superuser can create it: " +
				"run CREATE EXTENSION <name> in this database as a superuser (or re-run db-bootstrap), then restore again"
		}
		return fmt.Errorf("psql restore failed, the database is unchanged: %w\n%s%s", err, out, hint)
	}
	if restoreClean {
		fmt.Println("✔ target cleaned and database restored (one transaction)")
	} else {
		fmt.Println("✔ database restored (single-transaction)")
	}

	if movedFrom != "" {
		fmt.Printf("✔ the files' recorded paths moved from %s to %s\n", movedFrom, cfg.Storage.ArtifactsPath)
	}

	// Restore artifacts.
	if info, err := os.Stat(artifactsSrc); err == nil && info.IsDir() {
		if cfg.Storage.ArtifactsPath == "" {
			fmt.Println("  (skipping artifacts: no storage.artifacts_path configured)")
		} else {
			if err := artifacts.restoreFrom(artifactsSrc); err != nil {
				return fmt.Errorf("restore artifacts: %w", err)
			}
			fmt.Printf("✔ artifacts restored to %s\n", cfg.Storage.ArtifactsPath)
		}
	}

	// Restore project workspaces.
	if info, err := os.Stat(workspacesSrc); err == nil && info.IsDir() {
		if cfg.Runtime.ProjectWorkspacePath == "" {
			fmt.Println("  (skipping project workspaces: no runtime.project_workspace_path configured)")
		} else {
			if err := moveWorktrees(workspacesSrc, cfg.Runtime.ProjectWorkspacePath); err != nil {
				return fmt.Errorf("restore project workspaces: %w", err)
			}
			if err := workspaces.restoreFrom(workspacesSrc); err != nil {
				return fmt.Errorf("restore project workspaces: %w", err)
			}
			fmt.Printf("✔ project workspaces restored to %s\n", cfg.Runtime.ProjectWorkspacePath)
		}
	}

	// secrets/ from a --restorable archive (#581 D4), into the directory
	// provision made, with its owner.
	if hasSecrets {
		n, err := restoreSecrets(secretsSrc, secretsDirFor(configPath))
		if err != nil {
			return fmt.Errorf("restore secrets: %w", err)
		}
		fmt.Printf("✔ %d secret file(s) restored to %s\n", n, secretsDirFor(configPath))
	}

	fmt.Println("\nrestore complete. Config files in the archive were NOT applied — compare against your current deployment manually and merge as needed.")
	return nil
}

// The tar.gz packaging + safe-extraction helpers moved to
// internal/archiveutil so the support-report bundle builder
// (internal/api + internal/cli/support_report.go) can reuse the SAME
// path-traversal / symlink guards rather than duplicating them (see
// https://docs.vornik.io §4.1/§7). These thin
// wrappers keep the existing call sites + tests in this package
// unchanged.

func copyFile(src, dst string) error { return archiveutil.CopyFile(src, dst) }

func copyDir(src, dst string) error { return archiveutil.CopyDir(src, dst, nil) }

// moveWorktrees makes the archived projects' task worktrees point at the folder
// they are restored to. Git records both ends of a worktree with absolute
// paths, so under another folder a task that waited for an approval could not
// go on: its worktree did not verify, and its branch still belonged to the old
// one (#1381). A pair whose ends do not name each other under one project
// folder was not intact before, and stays for the daemon to judge: the
// worktree's end is a file that an agent can write.
func moveWorktrees(archived, target string) error {
	target, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	ends, err := filepath.Glob(filepath.Join(archived, "*", ".git", "worktrees", "*", "gitdir"))
	if err != nil {
		return err
	}
	for _, end := range ends {
		admin := filepath.Dir(end)
		id := filepath.Base(admin)
		project := filepath.Dir(filepath.Dir(filepath.Dir(admin)))
		pointer := filepath.Join(project, ".worktrees", id, ".git")
		if st, err := os.Lstat(pointer); err != nil || !st.Mode().IsRegular() {
			continue
		}
		toWorktree, err := os.ReadFile(end)
		if err != nil {
			return err
		}
		toAdmin, err := os.ReadFile(pointer)
		if err != nil {
			return err
		}
		names := func(root string) (string, string) {
			return filepath.Join(root, ".worktrees", id, ".git") + "\n", "gitdir: " + filepath.Join(root, ".git", "worktrees", id) + "\n"
		}
		old, ok := strings.CutSuffix(strings.TrimSpace(string(toWorktree)), filepath.Join("/", ".worktrees", id, ".git"))
		if !ok {
			continue
		}
		if a, b := names(old); a != string(toWorktree) || b != string(toAdmin) {
			continue
		}
		a, b := names(filepath.Join(target, filepath.Base(project)))
		if err := os.WriteFile(end, []byte(a), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(pointer, []byte(b), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func tarGzDir(dir, out string) error { return archiveutil.TarGzDir(dir, out) }

// untarGz extracts the operator's own backup. UntarGz's limits are for an
// archive somebody else sends: with them a backup of more than 100,000 files,
// or 10 GiB unpacked, could be made and not restored (#1381).
func untarGz(archive, dir string) error {
	err := archiveutil.UntarGzWithLimits(archive, dir, archiveutil.ExtractLimits{MaxEntries: math.MaxInt, MaxBytes: math.MaxInt64})
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.Is(err, gzip.ErrChecksum) || errors.Is(err, gzip.ErrHeader) || errors.Is(err, tar.ErrHeader) {
		return fmt.Errorf("%s is damaged or cut short: %w", archive, err)
	}
	return err
}

func fileSize(p string) int64 { return archiveutil.FileSize(p) }

// checkTargetEmpty connects to the target DB and refuses the
// restore when projects or tasks already hold rows. Returns nil
// when the DB looks fresh — either both probe tables are empty
// or the tables don't exist yet (brand-new install before
// migrations).
//
// Why these two tables: projects is the operator's primary
// identity surface (anything in it is operator-curated content),
// and tasks is the only other table that could realistically
// hold legitimate work in a "fresh" install. Counting both keeps
// the guard tight without enumerating every table.
//
// Implementation: two queries per table. First a to_regclass
// probe (returns NULL when the table doesn't exist); then a
// COUNT only when the table exists. Keeps the SQL readable and
// avoids the awkward "COALESCE around a subquery in a WHERE
// clause" form.
func checkTargetEmpty(db *config.DatabaseConfig) error {
	ctx, conn, fail, done, err := restoreProbe(db)
	if err != nil {
		return err
	}
	defer done()
	// Allowlist for defensive table-name interpolation. The two
	// names are compile-time constants in this function; the
	// allowlist exists so a future caller can't widen the call
	// site without thinking about SQL-injection safety.
	allow := map[string]struct{}{"projects": {}, "tasks": {}}
	for _, table := range []string{"projects", "tasks"} {
		if _, ok := allow[table]; !ok {
			return fmt.Errorf("internal: refusing to probe unknown table %q", table)
		}
		var exists bool
		if err := conn.QueryRowContext(ctx,
			"SELECT to_regclass('public.' || $1) IS NOT NULL",
			table,
		).Scan(&exists); err != nil {
			return fail("probe "+table+" existence", err)
		}
		if !exists {
			continue
		}
		var n int
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
			return fail("probe "+table+" row count", err)
		}
		if n > 0 {
			return fmt.Errorf("refusing restore: target database has %d %s row(s)", n, table)
		}
	}
	return nil
}

// checkTargetSchemaAbsent (B-8) returns an error when the target
// database already carries a vornik-owned schema — either because
// the daemon started and ran its migrations, or because a previous
// restore left tables behind. The detection is two-pronged so it
// catches both the migrations-path (a populated `migrations` table)
// and the bootstrap-SQL-path (typed enum like artifact_class
// already exists even when `migrations` is empty).
//
// Returns nil when the target looks unconditionally safe to
// restore into: no `migrations` rows AND none of the canonical
// vornik-owned types present.
func checkTargetSchemaAbsent(db *config.DatabaseConfig) error {
	ctx, conn, fail, done, err := restoreProbe(db)
	if err != nil {
		return err
	}
	defer done()

	// Probe 1: the migrations bookkeeping table. If it exists with
	// rows, the daemon has applied at least one migration against
	// this database — the schema is loaded.
	var migrationsExists bool
	if err := conn.QueryRowContext(ctx,
		"SELECT to_regclass('public.migrations') IS NOT NULL",
	).Scan(&migrationsExists); err != nil {
		return fail("probe migrations existence", err)
	}
	if migrationsExists {
		var n int
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM migrations").Scan(&n); err != nil {
			return fail("probe migrations row count", err)
		}
		if n > 0 {
			return fmt.Errorf("refusing restore: target database has %d applied migration(s) — schema already loaded", n)
		}
	}

	// Probe 2: a small allowlist of vornik-owned PG types. These
	// come from the bootstrap SQL (deployments/postgres/schema/
	// 001_initial.sql) and a `CREATE TYPE` in the dump can't be
	// idempotent — psql hits "already exists" and bails out.
	// Allowlist of canonical types kept narrow so future operator
	// types in the same DB don't trip the gate.
	vornikTypes := []string{"artifact_class", "task_status", "execution_status"}
	for _, typ := range vornikTypes {
		var exists bool
		if err := conn.QueryRowContext(ctx,
			"SELECT EXISTS (SELECT 1 FROM pg_type WHERE typname = $1)",
			typ,
		).Scan(&exists); err != nil {
			return fail("probe pg_type "+typ, err)
		}
		if exists {
			return fmt.Errorf("refusing restore: target database already defines vornik type %q", typ)
		}
	}
	return nil
}

// cleanTargetSQL is --clean (B-8, rewritten for GitHub #864). It runs as the
// first file of the replay's single transaction and drops, with CASCADE, every
// object in public that is not a member of an extension: tables (plain,
// partitioned, foreign), views, materialized views, sequences, routines,
// standalone types and domains, and text-search configurations. The schema
// and the extensions stay.
//
// It used to DROP SCHEMA public CASCADE in a transaction of its own. That also
// dropped the vector extension, which the superuser creates (db-bootstrap) and
// the daemon's role cannot recreate, and it committed before the replay ran: a
// replay that then failed left an empty database. An object here that the
// role cannot drop now fails the one transaction, and nothing changes.
const cleanTargetSQL = `DO $vornik_clean$
DECLARE
  stmts text[];
  stmt  text;
BEGIN
  -- Every statement is built BEFORE anything is dropped: a name read from
  -- the catalogue after an earlier CASCADE removed the object prints as its
  -- OID, which is not a name (GitHub #864 follow-up). IF EXISTS then skips
  -- what an earlier CASCADE already removed. Order: relations, sequences,
  -- routines, types, text-search configurations.
  SELECT coalesce(array_agg(q ORDER BY ord, n), '{}') INTO stmts FROM (
    SELECT 1 AS ord, c.oid::regclass::text AS n, format('DROP %s IF EXISTS %s CASCADE', CASE c.relkind
        WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW' WHEN 'f' THEN 'FOREIGN TABLE' ELSE 'TABLE' END,
        c.oid::regclass::text) AS q
      FROM pg_class c
     WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r','p','f','v','m')
       AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
    UNION ALL
    SELECT 2, c.oid::regclass::text, format('DROP SEQUENCE IF EXISTS %s CASCADE', c.oid::regclass::text)
      FROM pg_class c
     WHERE c.relnamespace = 'public'::regnamespace AND c.relkind = 'S'
       AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
    UNION ALL
    SELECT 3, p.oid::regprocedure::text, format('DROP %s IF EXISTS %s CASCADE', CASE p.prokind
        WHEN 'p' THEN 'PROCEDURE' WHEN 'a' THEN 'AGGREGATE' ELSE 'FUNCTION' END, p.oid::regprocedure::text)
      FROM pg_proc p
     WHERE p.pronamespace = 'public'::regnamespace
       AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
    UNION ALL
    SELECT 4, t.oid::regtype::text, format('DROP %s IF EXISTS %s CASCADE', CASE t.typtype WHEN 'd' THEN 'DOMAIN' ELSE 'TYPE' END,
        t.oid::regtype::text)
      FROM pg_type t
     WHERE t.typnamespace = 'public'::regnamespace AND t.typtype IN ('e','c','d','r','m')
       AND (t.typtype <> 'c' OR (SELECT relkind FROM pg_class WHERE oid = t.typrelid) = 'c')
       AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e')
    UNION ALL
    SELECT 5, format('%I.%I', n.nspname, c.cfgname), format('DROP TEXT SEARCH CONFIGURATION IF EXISTS %I.%I CASCADE', n.nspname, c.cfgname)
      FROM pg_ts_config c JOIN pg_namespace n ON n.oid = c.cfgnamespace
     WHERE c.cfgnamespace = 'public'::regnamespace
       AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_ts_config'::regclass AND d.objid = c.oid AND d.deptype = 'e')
  ) AS s;
  FOREACH stmt IN ARRAY stmts LOOP
    EXECUTE stmt;
  END LOOP;
END
$vornik_clean$;
`

// writeRestoreDump copies a pg_dump plain-SQL file to out without what a
// restore must not replay (GitHub #864, #1410):
//
//   - COMMENT ON EXTENSION: only the extension's owner may run it, and on a
//     packaged instance the superuser owns vector, so the daemon's role fails
//     ("must be owner of extension vector"). The comment is the extension's
//     own, written again by CREATE EXTENSION; nothing of vornik's is lost.
//   - SET transaction_timeout = 0: pg_dump 17 and later write it, and a 16
//     server refuses the parameter. 0 is the default, so dropping it changes
//     nothing on a server that knows it.
//   - \restrict and \unrestrict, with which pg_dump has bracketed its output
//     since 13.22, 14.19, 15.14, 16.10 and 17.6. The restore is already in
//     that mode under its own key, where both are refused. Only the pair that
//     pg_dump writes is dropped: \restrict before the first statement, and
//     \unrestrict with the same key. Any other stays and stops the restore.
//
// The filter runs at restore time, so archives written before it restore.
// A COMMENT ON EXTENSION is dropped as a whole statement: pg_dump writes the
// comment's text verbatim, so it can span lines, and the statement ends at
// the first line that ends with ";" outside a string literal (an even count
// of single quotes so far; two apostrophes are a quote inside one). A dump
// that ends inside one refuses the restore before anything runs.
//
// It returns the newest migration the dump's database had, 0 when the dump
// lists none.
func writeRestoreDump(in, out string) (newest int, err error) {
	src, err := os.Open(in)
	if err != nil {
		return 0, fmt.Errorf("open the dump: %w", err)
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, fmt.Errorf("create the replay copy: %w", err)
	}
	r, w := bufio.NewReaderSize(src, 1<<20), bufio.NewWriterSize(dst, 1<<20)
	inComment, quotes, startLine := false, 0, 0
	inMigrations := false
	var pair restrictPair
	for lineNo := 1; ; lineNo++ {
		line, readErr := r.ReadString('\n')
		if readErr != nil && readErr != io.EOF {
			_ = dst.Close()
			return 0, fmt.Errorf("read the dump: %w", readErr)
		}
		body := strings.TrimRight(line, "\r\n")
		if inMigrations {
			version, _, _ := strings.Cut(body, "\t")
			if n, err := strconv.Atoi(version); err == nil {
				newest = max(newest, n)
			}
			inMigrations = body != `\.`
		} else {
			inMigrations = strings.HasPrefix(body, "COPY public.migrations (version,")
		}
		switch {
		case pair.has(body):
		case inComment || strings.HasPrefix(body, "COMMENT ON EXTENSION "):
			if !inComment {
				inComment, quotes, startLine = true, 0, lineNo
			}
			quotes += strings.Count(body, "'")
			if quotes%2 == 0 && strings.HasSuffix(body, ";") {
				inComment = false
			}
		case body == "SET transaction_timeout = 0;":
		default:
			if _, err := w.WriteString(line); err != nil {
				_ = dst.Close()
				return 0, fmt.Errorf("write the replay copy: %w", err)
			}
		}
		if readErr == io.EOF {
			break
		}
	}
	if inComment {
		_ = dst.Close()
		return 0, fmt.Errorf("the dump ends inside the COMMENT ON EXTENSION that starts at line %d; refusing to replay it (nothing was changed)", startLine)
	}
	if err := w.Flush(); err != nil {
		_ = dst.Close()
		return 0, fmt.Errorf("write the replay copy: %w", err)
	}
	return newest, dst.Close()
}

// restrictPair finds the \restrict and \unrestrict that pg_dump writes around a
// dump, line by line.
type restrictPair struct {
	pastHeader bool   // a line that is neither empty nor a comment was seen
	end        string // the \unrestrict that belongs to the header's \restrict
}

// has reports whether line is one of the pair. An \unrestrict with the same key
// counts wherever it stands: without it psql only stays restricted.
func (p *restrictPair) has(line string) bool {
	if p.pastHeader || line == "" || strings.HasPrefix(line, "--") {
		return p.end != "" && line == p.end
	}
	p.pastHeader = true
	key, ok := strings.CutPrefix(line, `\restrict `)
	if ok {
		p.end = `\unrestrict ` + key
	}
	return ok
}

// markerArtifactsPath starts the marker file's second line.
const markerArtifactsPath = "artifacts_path: "

// archivedArtifactsPath is the artifacts folder of the installation that made
// the archive: from the marker, or for an archive made before 2027.1.0 from its
// config.yaml. Empty when neither names one.
func archivedArtifactsPath(staging string) string {
	marker, _ := os.ReadFile(filepath.Join(staging, "VORNIK_BACKUP"))
	for _, line := range strings.Split(string(marker), "\n") {
		if p, ok := strings.CutPrefix(line, markerArtifactsPath); ok && filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
	}
	var old struct {
		Storage   config.StorageConfig `yaml:"storage"`
		Artifacts config.StorageConfig `yaml:"artifacts"`
	}
	b, err := os.ReadFile(filepath.Join(staging, "config.yaml"))
	if err != nil || yaml.Unmarshal(b, &old) != nil {
		return ""
	}
	p := old.Artifacts.ArtifactsPath // the loader lets it win, too
	if p == "" {
		p = old.Storage.ArtifactsPath
	}
	if !filepath.IsAbs(p) {
		return ""
	}
	return filepath.Clean(p)
}

// moveArtifactsSQL runs after the replay, in its transaction. The database
// records each file with its absolute path, and the daemon opens nothing
// outside its artifacts folder, so on a machine with another folder every old
// file was unreadable (#1381). In the JSON columns only a string that starts
// with the old folder changes: what a waiting task hands to its next step.
func moveArtifactsSQL(from, to string) string {
	from, to = strings.TrimRight(from, "/")+"/", strings.TrimRight(to, "/")+"/"
	inJSON := func(p string) string {
		// As PostgreSQL prints it: Marshal would write & as \u0026.
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(p)
		return strings.TrimSuffix(b.String(), "\"\n")
	}
	// The tag around each statement is one that neither folder contains.
	body := "$vornik_move$"
	for i := 0; strings.Contains(from+to, body); i++ {
		body = fmt.Sprintf("$vornik_move_%d$", i)
	}
	var b strings.Builder
	column := func(table, column, set, where string) {
		// An archive of an older version may lack the table. Its triggers rest,
		// or every old run would say that it was changed at the restore.
		fmt.Fprintf(&b, "DO %s BEGIN IF to_regclass('public.%s') IS NOT NULL THEN\n  ALTER TABLE public.%s DISABLE TRIGGER USER;\n  UPDATE public.%s SET %s = %s WHERE %s;\n  ALTER TABLE public.%s ENABLE TRIGGER USER;\nEND IF; END %s;\n",
			body, table, table, table, column, set, where, table, body)
	}
	for _, table := range []string{"artifacts", "extracted_documents"} {
		column(table, "storage_path", fmt.Sprintf("%s || substr(storage_path, length(%s) + 1)", pq.QuoteLiteral(to), pq.QuoteLiteral(from)),
			fmt.Sprintf("starts_with(storage_path, %s)", pq.QuoteLiteral(from)))
	}
	old, moved := pq.QuoteLiteral(inJSON(from)), pq.QuoteLiteral(inJSON(to))
	for _, c := range [][2]string{{"executions", "state_snapshot"}, {"executions", "result"}, {"tasks", "payload"}} {
		column(c[0], c[1], fmt.Sprintf("replace(%s::text, %s, %s)::jsonb", c[1], old, moved), fmt.Sprintf("strpos(%s::text, %s) > 0", c[1], old))
	}
	return b.String()
}

// restoreDSN is how restore reaches the target database for its own questions,
// with the escaping the daemon uses: a password may hold a space or a quote.
func restoreDSN(db *config.DatabaseConfig) string {
	return postgres.Config{Host: db.Host, Port: db.Port, User: db.User, Password: db.Password,
		Database: db.Name, SSLMode: fallbackSSLMode(db.SSLMode)}.DSN()
}

// fallbackSSLMode picks a safe default when the config didn't set
// one. Mirrors the daemon's connection-builder default.
func fallbackSSLMode(in string) string {
	if strings.TrimSpace(in) == "" {
		return "disable"
	}
	return in
}

// pgClientEnv is the environment of pg_dump and psql. They get the way to the
// database that the daemon's driver uses. Without it libpq takes "prefer": it
// checks no certificate and goes on without TLS when the server says it has
// none, whatever database.sslmode asks for (GitHub #1804).
func pgClientEnv(db *config.DatabaseConfig, pgpassPath string) []string {
	env := append(os.Environ(), "PGPASSFILE="+pgpassPath)
	mode := strings.TrimSpace(db.SSLMode)
	strict := []string{"require", "verify-ca", "verify-full"} // weakest first
	if want := slices.Index(strict, mode); want < 0 || slices.Index(strict, os.Getenv("PGSSLMODE")) > want {
		return env // nothing to enforce, or the environment asks for more
	}
	env = append(env, "PGSSLMODE="+mode)
	// The driver trusts the system's certificates; libpq reads only
	// ~/.postgresql/root.crt and would refuse a server the daemon accepts.
	if mode != "require" && os.Getenv("PGSSLROOTCERT") == "" {
		if roots := systemRootsFile(); roots != "" {
			env = append(env, "PGSSLROOTCERT="+roots)
		}
	}
	return env
}

// systemRootsFile is the file from which Go reads the system's certificates
// (crypto/x509), or "" when there is none.
func systemRootsFile() string {
	if f := os.Getenv("SSL_CERT_FILE"); f != "" {
		return f
	}
	for _, f := range []string{
		"/etc/ssl/certs/ca-certificates.crt",                // Debian, Ubuntu, Alpine
		"/etc/pki/tls/certs/ca-bundle.crt",                  // Fedora, RHEL
		"/etc/ssl/ca-bundle.pem",                            // openSUSE
		"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", // RHEL 7 and later
		"/etc/ssl/cert.pem",                                 // Alpine, macOS
	} {
		if _, err := os.Stat(f); err == nil {
			return f
		}
	}
	return ""
}

// writePGPassFile writes a short-lived .pgpass-format file holding the
// database password with 0600 permissions, and returns the path + a
// cleanup callback the caller must defer. pg_dump / psql pick the file up
// via PGPASSFILE, so the password never travels through the process
// environment.
func writePGPassFile(db *config.DatabaseConfig) (string, func(), error) {
	f, err := os.CreateTemp("", "vornik-pgpass-*")
	if err != nil {
		return "", func() {}, err
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		cleanup()
		return "", func() {}, err
	}
	// .pgpass format: host:port:database:user:password. Colons and
	// backslashes in any field must be backslash-escaped.
	esc := func(s string) string {
		s = strings.ReplaceAll(s, `\`, `\\`)
		s = strings.ReplaceAll(s, `:`, `\:`)
		return s
	}
	line := fmt.Sprintf("%s:%d:%s:%s:%s\n",
		esc(db.Host), db.Port, esc(db.Name), esc(db.User), esc(db.Password))
	if _, err := f.WriteString(line); err != nil {
		_ = f.Close()
		cleanup()
		return "", func() {}, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return path, cleanup, nil
}
