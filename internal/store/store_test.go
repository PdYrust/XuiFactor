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
