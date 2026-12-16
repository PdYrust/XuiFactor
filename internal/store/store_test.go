package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestValidateSchemaAndMigrate(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createTestSchema(t, dbPath)

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	if err := st.ValidateRequiredSchema(ctx); err != nil {
		t.Fatalf("validate schema: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	for _, table := range []string{"xui_factor_rules", "xui_factor_scopes", "xui_factor_excludes", "xui_factor_overrides"} {
		var name string
		if err := st.db.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&name); err != nil {
			t.Fatalf("metadata table %s missing: %v", table, err)
		}
	}
}

func TestMigrateUpgradesOldSingleUserMetadataIdempotently(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createTestSchema(t, dbPath)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	execTestSQL(t, db, `
		INSERT INTO client_traffics(id, inbound_id, enable, email, up, down, expiry_time, total, reset, last_online)
		VALUES(1, 7, 1, 'old@example.com', 10, 20, 0, 0, 0, 0)
	`)
	execTestSQL(t, db, `
		CREATE TABLE xui_factor_rules (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			inbound_id INTEGER,
			email TEXT NOT NULL,
			factor_ppm INTEGER NOT NULL,
			state TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)
	`)
	execTestSQL(t, db, `
		CREATE TABLE xui_factor_rule_clients (
			rule_id INTEGER NOT NULL,
			traffic_id INTEGER NOT NULL,
			last_up INTEGER NOT NULL,
			last_down INTEGER NOT NULL,
			last_all_time INTEGER NOT NULL,
			PRIMARY KEY(rule_id, traffic_id)
		)
	`)
	execTestSQL(t, db, `
		INSERT INTO xui_factor_rules(id, inbound_id, email, factor_ppm, state, created_at, updated_at)
		VALUES(1, 7, 'old@example.com', 2000000, 'active', 100, 200)
	`)
	execTestSQL(t, db, `
		INSERT INTO xui_factor_rule_clients(rule_id, traffic_id, last_up, last_down, last_all_time)
		VALUES(1, 1, 10, 20, 30)
	`)
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	for _, column := range []string{"inbound_id", "email", "rem_up", "rem_down", "missing_since", "updated_at"} {
		if !testColumnExists(t, st.db, "xui_factor_rule_clients", column) {
			t.Fatalf("xui_factor_rule_clients.%s missing after migration", column)
		}
	}
	for _, column := range []string{"last_all_time", "rem_all_time"} {
		if testColumnExists(t, st.db, "xui_factor_rule_clients", column) {
			t.Fatalf("xui_factor_rule_clients.%s still present after migration", column)
		}
	}
	var inboundID, up, down, ruleClients int64
	var email string
	err = st.db.QueryRowContext(ctx, `
		SELECT inbound_id, email
		FROM xui_factor_rule_clients
		WHERE rule_id = 1 AND traffic_id = 1
	`).Scan(&inboundID, &email)
	if err != nil {
		t.Fatalf("read rule client identity: %v", err)
	}
	if inboundID != 7 || email != "old@example.com" {
		t.Fatalf("identity = inbound=%d email=%q, want inbound=7 email=old@example.com", inboundID, email)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT up, down FROM client_traffics WHERE id=1`).Scan(&up, &down); err != nil {
		t.Fatalf("read counters: %v", err)
	}
	if up != 10 || down != 20 {
		t.Fatalf("migration changed counters: up=%d down=%d", up, down)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM xui_factor_rule_clients`).Scan(&ruleClients); err != nil {
		t.Fatalf("count rule clients: %v", err)
	}
	if ruleClients != 1 {
		t.Fatalf("rule clients = %d, want 1", ruleClients)
	}
	var schemaVersion string
	if err := st.db.QueryRowContext(ctx, `SELECT value FROM xui_factor_meta WHERE key='schema_version'`).Scan(&schemaVersion); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if schemaVersion != "3" {
		t.Fatalf("schema version = %q, want 3", schemaVersion)
	}
}

func TestMigrateUpgradesPolicyScopeAndAuditMetadata(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createTestSchema(t, dbPath)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	execTestSQL(t, db, `
		INSERT INTO client_traffics(id, inbound_id, enable, email, up, down, expiry_time, total, reset, last_online)
		VALUES(1, 1, 1, 'policy@example.com', 100, 200, 0, 0, 0, 0)
	`)
	execTestSQL(t, db, `
		CREATE TABLE xui_factor_rules (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT,
			inbound_id INTEGER,
			email TEXT NOT NULL,
			factor_ppm INTEGER NOT NULL,
			state TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			activated_at INTEGER,
			paused_at INTEGER,
			disabled_at INTEGER
		)
	`)
	execTestSQL(t, db, `
		CREATE TABLE xui_factor_rule_clients (
			rule_id INTEGER NOT NULL,
			traffic_id INTEGER NOT NULL,
			inbound_id INTEGER NOT NULL,
			email TEXT NOT NULL,
			last_up INTEGER NOT NULL,
			last_down INTEGER NOT NULL,
			last_all_time INTEGER NOT NULL,
			rem_up INTEGER NOT NULL DEFAULT 0,
			rem_down INTEGER NOT NULL DEFAULT 0,
			rem_all_time INTEGER NOT NULL DEFAULT 0,
			missing_since INTEGER,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY(rule_id, traffic_id)
		)
	`)
	execTestSQL(t, db, `
		CREATE TABLE xui_factor_scopes (
			rule_id INTEGER PRIMARY KEY,
			inbound_id INTEGER,
			limited_only INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)
	`)
	execTestSQL(t, db, `
		CREATE TABLE xui_factor_excludes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			traffic_id INTEGER NOT NULL,
			inbound_id INTEGER NOT NULL,
			email TEXT NOT NULL,
			state TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)
	`)
	execTestSQL(t, db, `
		CREATE TABLE xui_factor_overrides (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			traffic_id INTEGER NOT NULL,
			inbound_id INTEGER NOT NULL,
			email TEXT NOT NULL,
			factor_ppm INTEGER NOT NULL,
			state TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)
	`)
	execTestSQL(t, db, `
		CREATE TABLE xui_factor_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			rule_id INTEGER,
			event_type TEXT NOT NULL,
			created_at INTEGER NOT NULL
		)
	`)
	execTestSQL(t, db, `
		INSERT INTO xui_factor_rules(id, name, inbound_id, email, factor_ppm, state, created_at, updated_at)
		VALUES(1, '', 1, '', 2000000, 'active', 100, 100)
	`)
	execTestSQL(t, db, `
		INSERT INTO xui_factor_rule_clients(rule_id, traffic_id, inbound_id, email, last_up, last_down, last_all_time, updated_at)
		VALUES(1, 1, 1, 'policy@example.com', 100, 200, 300, 100)
	`)
	execTestSQL(t, db, `INSERT INTO xui_factor_scopes(rule_id, inbound_id, limited_only, created_at, updated_at) VALUES(1, 1, 0, 100, 100)`)
	execTestSQL(t, db, `INSERT INTO xui_factor_excludes(id, traffic_id, inbound_id, email, state, created_at, updated_at) VALUES(1, 1, 1, 'policy@example.com', 'active', 100, 100)`)
	execTestSQL(t, db, `INSERT INTO xui_factor_overrides(id, traffic_id, inbound_id, email, factor_ppm, state, created_at, updated_at) VALUES(1, 1, 1, 'policy@example.com', 1200000, 'active', 100, 100)`)
	execTestSQL(t, db, `INSERT INTO xui_factor_events(id, rule_id, event_type, created_at) VALUES(1, 1, 'traffic_applied', 100)`)
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	for table, columns := range map[string][]string{
		"xui_factor_scopes":    {"include_disabled_clients", "once"},
		"xui_factor_excludes":  {"note", "activated_at", "disabled_at"},
		"xui_factor_overrides": {"note", "activated_at", "disabled_at"},
		"xui_factor_events":    {"message"},
	} {
		for _, column := range columns {
			if !testColumnExists(t, st.db, table, column) {
				t.Fatalf("%s.%s missing after migration", table, column)
			}
		}
	}
	for _, column := range []string{"last_all_time", "rem_all_time"} {
		if testColumnExists(t, st.db, "xui_factor_rule_clients", column) {
			t.Fatalf("xui_factor_rule_clients.%s still present after migration", column)
		}
	}
	if _, err := st.ListExcludes(ctx, false, nil); err != nil {
		t.Fatalf("list excludes after migration: %v", err)
	}
	if _, err := st.ListOverrides(ctx, false, nil); err != nil {
		t.Fatalf("list overrides after migration: %v", err)
	}
	events, err := st.ListEvents(ctx, EventFilter{Limit: 10})
	if err != nil {
		t.Fatalf("list events after migration: %v", err)
	}
	if len(events) != 1 || events[0].Message != "" {
		t.Fatalf("events after migration = %#v, want one empty-message event", events)
	}
}

func TestValidateSchemaRejectsMissingColumn(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	execTestSQL(t, db, `CREATE TABLE inbounds (id INTEGER PRIMARY KEY)`)
	execTestSQL(t, db, `CREATE TABLE clients (
		id INTEGER PRIMARY KEY,
		email TEXT
	)`)
	execTestSQL(t, db, `CREATE TABLE client_inbounds (
		client_id INTEGER NOT NULL,
		inbound_id INTEGER NOT NULL
	)`)
	execTestSQL(t, db, `
		CREATE TABLE client_traffics (
			id INTEGER,
			inbound_id INTEGER,
			enable numeric,
			email TEXT,
			up INTEGER,
			down INTEGER,
			expiry_time INTEGER,
			reset INTEGER,
			last_online INTEGER
		)
	`)
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	err = st.ValidateRequiredSchema(ctx)
	if !errors.Is(err, ErrSchema) {
		t.Fatalf("expected ErrSchema, got %v", err)
	}
	if !strings.Contains(err.Error(), "client_traffics.total") {
		t.Fatalf("expected missing total column error, got %v", err)
	}
}

func TestValidateSchemaRejectsPanelWithAllTimeCounter(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createTestSchema(t, dbPath)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	execTestSQL(t, db, `ALTER TABLE client_traffics ADD COLUMN all_time INTEGER`)
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	err = st.ValidateRequiredSchema(ctx)
	if !errors.Is(err, ErrSchema) {
		t.Fatalf("expected ErrSchema, got %v", err)
	}
	if !strings.Contains(err.Error(), "all_time") || !strings.Contains(err.Error(), "upgrade 3x-ui") {
		t.Fatalf("expected panel upgrade hint, got %v", err)
	}
}

func TestMigrateKeepsOneActivePolicyPerClient(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createTestSchema(t, dbPath)

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("first migrate: %v", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	execTestSQL(t, db, `
		INSERT INTO xui_factor_excludes(traffic_id, inbound_id, email, state, created_at, updated_at, activated_at)
		VALUES(1, 10, 'policy@example.com', 'active', 100, 100, 100),
		      (1, 11, 'policy@example.com', 'active', 200, 200, 200)
	`)
	execTestSQL(t, db, `
		INSERT INTO xui_factor_overrides(traffic_id, inbound_id, email, factor_ppm, state, created_at, updated_at, activated_at)
		VALUES(1, 10, 'policy@example.com', 1200000, 'active', 100, 100, 100),
		      (1, 11, 'policy@example.com', 1500000, 'active', 200, 200, 200)
	`)
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}

	for _, table := range []string{"xui_factor_excludes", "xui_factor_overrides"} {
		var active, total int
		if err := st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE state = 'active'").Scan(&active); err != nil {
			t.Fatalf("count active %s: %v", table, err)
		}
		if err := st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&total); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if active != 1 || total != 2 {
			t.Fatalf("%s rows = total %d active %d, want total 2 active 1", table, total, active)
		}
		var inboundID int64
		if err := st.db.QueryRowContext(ctx, "SELECT inbound_id FROM "+table+" WHERE state = 'active'").Scan(&inboundID); err != nil {
			t.Fatalf("read active %s: %v", table, err)
		}
		if inboundID != 11 {
			t.Fatalf("active %s inbound = %d, want newest row (11)", table, inboundID)
		}
	}
}

func TestOpenOrValidateRejectsCorruptDatabase(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	if err := os.WriteFile(dbPath, []byte("not a sqlite database"), 0o644); err != nil {
		t.Fatalf("write corrupt db: %v", err)
	}

	st, err := Open(ctx, dbPath, time.Second)
	if err == nil {
		err = st.ValidateRequiredSchema(ctx)
		_ = st.Close()
	}
	if err == nil {
		t.Fatal("expected corrupt database error")
	}
	if !strings.Contains(err.Error(), "valid SQLite database") {
		t.Fatalf("expected valid SQLite error, got %v", err)
	}
}

func TestLockedDatabaseReportsBusyTimeout(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createTestSchema(t, dbPath)

	lockDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open locking sqlite: %v", err)
	}
	defer lockDB.Close()
	if _, err := lockDB.Exec(`BEGIN IMMEDIATE`); err != nil {
		t.Fatalf("begin locking transaction: %v", err)
	}
	defer lockDB.Exec(`ROLLBACK`)

	st, err := Open(ctx, dbPath, 10*time.Millisecond)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	err = st.Migrate(ctx)
	if err == nil {
		t.Fatal("expected busy timeout error")
	}
	if !strings.Contains(err.Error(), "locked or busy after busy timeout") {
		t.Fatalf("expected busy timeout message, got %v", err)
	}
}

func TestMigrateFailureIsOperatorReadable(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createTestSchema(t, dbPath)

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	execTestSQL(t, db, `CREATE TABLE idx_xui_factor_rules_state (id INTEGER PRIMARY KEY)`)
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	err = st.Migrate(ctx)
	if err == nil {
		t.Fatal("expected migration failure")
	}
	if !strings.Contains(err.Error(), "metadata migration") {
		t.Fatalf("expected metadata migration error, got %v", err)
	}
}

func TestBackupDoesNotOverwriteExistingPathAndIsUsable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "x-ui.db")
	backupDir := filepath.Join(dir, "backups")
	createTestSchema(t, dbPath)

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	execTestSQL(t, db, `
		INSERT INTO client_traffics(id, inbound_id, enable, email, up, down, expiry_time, total, reset, last_online)
		VALUES(1, 1, 1, 'backup@example.com', 10, 20, 0, 0, 0, 0)
	`)
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	now := time.Date(2026, 5, 16, 10, 0, 0, 0, time.UTC)
	if err := os.MkdirAll(backupDir, 0o750); err != nil {
		t.Fatalf("create backup dir: %v", err)
	}
	existing := filepath.Join(backupDir, "x-ui-20260516T100000Z.db")
	if err := os.WriteFile(existing, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write existing backup: %v", err)
	}

	backupPath, err := st.Backup(ctx, backupDir, now)
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if backupPath == existing {
		t.Fatalf("backup overwrote existing path %s", existing)
	}
	data, err := os.ReadFile(existing)
	if err != nil {
		t.Fatalf("read existing backup: %v", err)
	}
	if string(data) != "keep" {
		t.Fatalf("existing backup changed: %q", string(data))
	}

	backupDB, err := sql.Open("sqlite", backupPath)
	if err != nil {
		t.Fatalf("open backup sqlite: %v", err)
	}
	defer backupDB.Close()
	var email string
	if err := backupDB.QueryRow(`SELECT email FROM client_traffics WHERE id=1`).Scan(&email); err != nil {
		t.Fatalf("query backup: %v", err)
	}
	if email != "backup@example.com" {
		t.Fatalf("backup email = %q", email)
	}
}

func TestPanelRoleDetectsMasterAndManagedPanel(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createTestSchema(t, dbPath)
	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	now := time.Unix(1_700_000_000, 0)

	role, err := st.PanelRole(ctx, now)
	if err != nil {
		t.Fatalf("panel role without node tables: %v", err)
	}
	if role.Name() != "standalone" {
		t.Fatalf("role = %#v, want standalone", role)
	}

	execTestSQL(t, st.db, `CREATE TABLE nodes (id INTEGER PRIMARY KEY, enable numeric)`)
	execTestSQL(t, st.db, `INSERT INTO nodes(id, enable) VALUES(1, 1), (2, 1), (3, 0)`)
	execTestSQL(t, st.db, `CREATE TABLE client_global_traffics (id INTEGER PRIMARY KEY, email TEXT, updated_at INTEGER)`)
	execTestSQL(t, st.db, `INSERT INTO client_global_traffics(email, updated_at) VALUES('user@example.com', ?)`, now.Add(-25*time.Hour).UnixMilli())
	role, err = st.PanelRole(ctx, now)
	if err != nil {
		t.Fatalf("panel role on a master: %v", err)
	}
	if role.Name() != "master" || role.Nodes != 2 {
		t.Fatalf("role = %#v, want master with 2 enabled nodes and stale master usage ignored", role)
	}

	execTestSQL(t, st.db, `UPDATE client_global_traffics SET updated_at = ?`, now.Add(-time.Minute).UnixMilli())
	role, err = st.PanelRole(ctx, now)
	if err != nil {
		t.Fatalf("panel role on a managed panel: %v", err)
	}
	if role.Name() != "node" || !role.Managed {
		t.Fatalf("role = %#v, want a managed node", role)
	}
}

func TestSQLiteMaintenanceLockBlocksWritesAndAllowsSharedLease(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createTestSchema(t, dbPath)

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// When no maintenance lock file exists, writes succeed without creating one.
	if err := st.WithImmediateTx(ctx, func(tx *Tx) error { return nil }); err != nil {
		t.Fatalf("write without lock file: %v", err)
	}
	lockPath := dbPath + ".maintenance-lock"
	if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("write should not create %s when absent", lockPath)
	}

	// A shared flock matches a running 3x-ui panel and must permit writes.
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("create maintenance lock: %v", err)
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatalf("acquire shared lock: %v", err)
	}
	if err := st.WithImmediateTx(ctx, func(tx *Tx) error { return nil }); err != nil {
		t.Fatalf("write under shared maintenance lock: %v", err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatalf("release shared lock: %v", err)
	}

	// An exclusive flock blocks writes immediately with ErrPanelMaintenance.
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("acquire exclusive lock: %v", err)
	}
	err = st.WithImmediateTx(ctx, func(tx *Tx) error {
		t.Fatal("write callback must not execute while exclusive maintenance lock is held")
		return nil
	})
	if !errors.Is(err, ErrPanelMaintenance) {
		t.Fatalf("write under exclusive lock = %v, want ErrPanelMaintenance", err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatalf("release exclusive lock: %v", err)
	}

	// Once released, writes resume normally.
	if err := st.WithImmediateTx(ctx, func(tx *Tx) error { return nil }); err != nil {
		t.Fatalf("write after exclusive lock released: %v", err)
	}
}

func TestSQLiteMaintenanceLockWorksWithFileURI(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createTestSchema(t, dbPath)

	st, err := Open(ctx, "file:"+dbPath, time.Second)
	if err != nil {
		t.Fatalf("open file URI store: %v", err)
	}
	defer st.Close()

	lockFile, err := os.OpenFile(dbPath+".maintenance-lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("create lock file: %v", err)
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("acquire exclusive lock: %v", err)
	}
	defer syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)

	err = st.WithImmediateTx(ctx, func(tx *Tx) error { return nil })
	if !errors.Is(err, ErrPanelMaintenance) {
		t.Fatalf("file URI write under exclusive lock = %v, want ErrPanelMaintenance", err)
	}
}

// createNodeTestSchema mirrors a 3x-ui master panel: inbounds carry node_id and
// node_client_traffics holds each node's reported counters per email.
func createNodeTestSchema(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	execTestSQL(t, db, `CREATE TABLE inbounds (id INTEGER PRIMARY KEY, node_id INTEGER)`)
	execTestSQL(t, db, `CREATE TABLE clients (
		id INTEGER PRIMARY KEY,
		email TEXT
	)`)
	execTestSQL(t, db, `CREATE TABLE client_inbounds (
		client_id INTEGER NOT NULL,
		inbound_id INTEGER NOT NULL,
		PRIMARY KEY(client_id, inbound_id)
	)`)
	execTestSQL(t, db, `
		CREATE TABLE client_traffics (
			id INTEGER PRIMARY KEY,
			inbound_id INTEGER,
			enable numeric,
			email TEXT UNIQUE,
			up INTEGER,
			down INTEGER,
			expiry_time INTEGER,
			total INTEGER,
			reset INTEGER,
			last_online INTEGER
		)`)
	execTestSQL(t, db, `CREATE TABLE node_client_traffics (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		node_id INTEGER NOT NULL,
		email TEXT NOT NULL,
		up INTEGER NOT NULL DEFAULT 0,
		down INTEGER NOT NULL DEFAULT 0,
		UNIQUE(node_id, email)
	)`)
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
}

func insertNodeTestClient(t *testing.T, dbPath string, clientID, trafficID int64, email string, up, down int64, inbounds ...int64) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	execTestSQL(t, db, `INSERT INTO clients(id, email) VALUES(?, ?)`, clientID, email)
	execTestSQL(t, db, `INSERT INTO client_traffics(id, inbound_id, enable, email, up, down, expiry_time, total, reset, last_online)
		VALUES(?, ?, 1, ?, ?, ?, 0, 0, 0, 0)`, trafficID, inbounds[0], email, up, down)
	for _, inboundID := range inbounds {
		execTestSQL(t, db, `INSERT INTO client_inbounds(client_id, inbound_id) VALUES(?, ?)`, clientID, inboundID)
	}
}

func setNodeTestCounter(t *testing.T, dbPath string, nodeID int64, email string, up, down int64) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	execTestSQL(t, db, `INSERT INTO node_client_traffics(node_id, email, up, down) VALUES(?, ?, ?, ?)
		ON CONFLICT(node_id, email) DO UPDATE SET up=excluded.up, down=excluded.down`, nodeID, email, up, down)
}

func TestListClientInboundRefsResolvesNodeIDs(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createNodeTestSchema(t, dbPath)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	execTestSQL(t, db, `INSERT INTO inbounds(id, node_id) VALUES(1, NULL), (10, 1), (20, 2)`)
	db.Close()
	insertNodeTestClient(t, dbPath, 1, 1, "ali@example.com", 1000, 1000, 1, 10, 20)

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	var refs []ClientInboundRef
	err = st.WithReadTx(ctx, func(tx *Tx) error {
		var err error
		refs, err = tx.ListClientInboundRefs(ctx, "ali@example.com")
		return err
	})
	if err != nil {
		t.Fatalf("list refs: %v", err)
	}
	want := []ClientInboundRef{{InboundID: 1}, {InboundID: 10, NodeID: ptrInt64(1)}, {InboundID: 20, NodeID: ptrInt64(2)}}
	if len(refs) != len(want) {
		t.Fatalf("refs = %#v, want %d entries", refs, len(want))
	}
	for i := range want {
		if refs[i].InboundID != want[i].InboundID || !sameInt64Ptr(refs[i].NodeID, want[i].NodeID) {
			t.Fatalf("refs[%d] = %#v, want %#v", i, refs[i], want[i])
		}
	}

	// Panels without the node_id column (and rows without inbounds) resolve to local.
	legacyPath := filepath.Join(t.TempDir(), "legacy.db")
	createTestSchema(t, legacyPath)
	legacyDB, err := sql.Open("sqlite", legacyPath)
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	execTestSQL(t, legacyDB, `INSERT INTO client_traffics(id, inbound_id, enable, email, up, down, expiry_time, total, reset, last_online)
		VALUES(1, 1, 1, 'legacy@example.com', 0, 0, 0, 0, 0, 0)`)
	execTestSQL(t, legacyDB, `INSERT INTO clients(id, email) VALUES(1, 'legacy@example.com')`)
	execTestSQL(t, legacyDB, `INSERT INTO client_inbounds(client_id, inbound_id) VALUES(1, 1)`)
	if err := legacyDB.Close(); err != nil {
		t.Fatalf("close legacy sqlite: %v", err)
	}
	legacy, err := Open(ctx, legacyPath, time.Second)
	if err != nil {
		t.Fatalf("open legacy store: %v", err)
	}
	defer legacy.Close()
	var legacyRefs []ClientInboundRef
	err = legacy.WithReadTx(ctx, func(tx *Tx) error {
		var err error
		legacyRefs, err = tx.ListClientInboundRefs(ctx, "legacy@example.com")
		return err
	})
	if err != nil {
		t.Fatalf("list legacy refs: %v", err)
	}
	if len(legacyRefs) != 1 || legacyRefs[0].InboundID != 1 || legacyRefs[0].NodeID != nil {
		t.Fatalf("legacy refs = %#v, want one local inbound", legacyRefs)
	}
}

func TestListNodeClientTrafficsAndSnapshots(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createNodeTestSchema(t, dbPath)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	execTestSQL(t, db, `INSERT INTO inbounds(id, node_id) VALUES(1, NULL), (10, 1), (20, 2)`)
	db.Close()
	insertNodeTestClient(t, dbPath, 1, 1, "ali@example.com", 1000, 1000, 1, 10, 20)
	setNodeTestCounter(t, dbPath, 1, "ali@example.com", 300, 400)
	setNodeTestCounter(t, dbPath, 2, "ali@example.com", 200, 100)

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	err = st.WithImmediateTx(ctx, func(tx *Tx) error {
		nodes, err := tx.ListNodeClientTraffics(ctx, "ali@example.com")
		if err != nil {
			return err
		}
		if len(nodes) != 2 || nodes[1].Up != 300 || nodes[1].Down != 400 || nodes[2].Up != 200 || nodes[2].Down != 100 {
			t.Fatalf("nodes = %#v", nodes)
		}
		snapshot, err := tx.SnapshotClientNodes(ctx, "ali@example.com", 500)
		if err != nil {
			return err
		}
		if len(snapshot) != 2 || snapshot[0].NodeID != 1 || snapshot[0].LastUp != 300 || snapshot[1].NodeID != 2 || snapshot[1].LastDown != 100 {
			t.Fatalf("snapshot = %#v", snapshot)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("node lookups: %v", err)
	}
}

func TestRuleClientNodeBaselinesRoundtripAndPrune(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	createNodeTestSchema(t, dbPath)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	execTestSQL(t, db, `INSERT INTO inbounds(id, node_id) VALUES(10, 1), (20, 2)`)
	db.Close()
	insertNodeTestClient(t, dbPath, 1, 1, "ali@example.com", 1000, 2000, 10, 20)
	setNodeTestCounter(t, dbPath, 1, "ali@example.com", 300, 400)
	setNodeTestCounter(t, dbPath, 2, "ali@example.com", 500, 600)

	st, err := Open(ctx, dbPath, time.Second)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var rule1, rule2 int64
	err = st.WithImmediateTx(ctx, func(tx *Tx) error {
		var err error
		rule1, err = tx.CreateRule(ctx, Rule{
			InboundID: 10, Email: "", FactorPPM: 2_000_000, State: StateActive, CreatedAt: 100, UpdatedAt: 100, ActivatedAt: ptrInt64(100),
		})
		if err != nil {
			return err
		}
		if err := tx.CreateScope(ctx, Scope{RuleID: rule1, InboundID: ptrInt64(10), CreatedAt: 100, UpdatedAt: 100}); err != nil {
			return err
		}
		nodes, err := tx.SnapshotClientNodes(ctx, "ali@example.com", 100)
		if err != nil {
			return err
		}
		if err := tx.CreateRuleClient(ctx, RuleClient{
			RuleID: rule1, TrafficID: 1, InboundID: 10, Email: "ali@example.com", LastUp: 1000, LastDown: 2000, UpdatedAt: 100,
		}); err != nil {
			return err
		}
		if err := tx.ReplaceRuleClientNodes(ctx, rule1, 1, nodes); err != nil {
			return err
		}

		// A second inbound scope on a different node does not conflict with rule1.
		rule2, err = tx.CreateRule(ctx, Rule{
			InboundID: 20, Email: "", FactorPPM: 3_000_000, State: StateActive, CreatedAt: 100, UpdatedAt: 100, ActivatedAt: ptrInt64(100),
		})
		if err != nil {
			return err
		}
		if err := tx.CreateScope(ctx, Scope{RuleID: rule2, InboundID: ptrInt64(20), CreatedAt: 100, UpdatedAt: 100}); err != nil {
			return err
		}
		conflict, err := tx.ConflictingRuleForScopeClient(ctx, 1, ptrInt64(20), ptrInt64(2), rule2, StateActive, StatePaused)
		if err != nil {
			return err
		}
		if conflict != nil {
			t.Fatalf("cross-node scope unexpectedly conflicted with rule %d", conflict.ID)
		}
		if err := tx.CreateRuleClient(ctx, RuleClient{
			RuleID: rule2, TrafficID: 1, InboundID: 20, Email: "ali@example.com", LastUp: 1000, LastDown: 2000, UpdatedAt: 100,
		}); err != nil {
			return err
		}
		if err := tx.ReplaceRuleClientNodes(ctx, rule2, 1, nodes); err != nil {
			return err
		}

		// CopyRuleClient copies node baselines too.
		rule3, err := tx.CreateRule(ctx, Rule{
			InboundID: 10, Email: "", FactorPPM: 2_000_000, State: StateActive, CreatedAt: 100, UpdatedAt: 100, ActivatedAt: ptrInt64(100),
		})
		if err != nil {
			return err
		}
		if err := tx.CopyRuleClient(ctx, rule1, rule3, 1); err != nil {
			return err
		}
		copiedNodes, err := tx.ListRuleClientNodes(ctx, rule3, 1)
		if err != nil {
			return err
		}
		if len(copiedNodes) != 2 || copiedNodes[1].LastUp != 300 || copiedNodes[2].LastDown != 600 {
			t.Fatalf("copied node baselines = %#v", copiedNodes)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("node baseline roundtrip: %v", err)
	}

	// Disabling rule1 and rule3 and running cleanup prunes their node baselines without touching rule2.
	err = st.WithImmediateTx(ctx, func(tx *Tx) error {
		if err := tx.SetRuleDisabled(ctx, rule1, 200); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id FROM xui_factor_rules WHERE id <> ? AND id <> ?`, rule1, rule2)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			if err := tx.SetRuleDisabled(ctx, id, 200); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("disable rules: %v", err)
	}
	if _, err := st.Cleanup(ctx, CleanupOptions{Now: 1000, MissingClientGrace: 30, DisabledRuleRetention: 100, AuditRetention: 1000}); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	var remaining int
	if err := st.queryRowContext(ctx, `SELECT COUNT(*) FROM xui_factor_rule_client_nodes`).Scan(&remaining); err != nil {
		t.Fatalf("count node baselines: %v", err)
	}
	if remaining != 2 {
		t.Fatalf("remaining node baselines = %d, want 2 (from active rule2)", remaining)
	}
}

func ptrInt64(v int64) *int64 { return &v }

func sameInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func createTestSchema(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	execTestSQL(t, db, `CREATE TABLE inbounds (id INTEGER PRIMARY KEY)`)
	execTestSQL(t, db, `CREATE TABLE clients (
		id INTEGER PRIMARY KEY,
		email TEXT
	)`)
	execTestSQL(t, db, `CREATE TABLE client_inbounds (
		client_id INTEGER NOT NULL,
		inbound_id INTEGER NOT NULL
	)`)
	execTestSQL(t, db, `
		CREATE TABLE client_traffics (
			id INTEGER,
			inbound_id INTEGER,
			enable numeric,
			email TEXT,
			up INTEGER,
			down INTEGER,
			expiry_time INTEGER,
			total INTEGER,
			reset INTEGER,
			last_online INTEGER
		)
	`)
}

func execTestSQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("exec SQL: %v", err)
	}
}

func testColumnExists(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatalf("read table info: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var defaultValue sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			t.Fatalf("scan table info: %v", err)
		}
		if name == column {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read table info rows: %v", err)
	}
	return false
}
