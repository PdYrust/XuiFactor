package daemon

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/PdYrust/XuiFactor/internal/config"
	"github.com/PdYrust/XuiFactor/internal/engine"
	"github.com/PdYrust/XuiFactor/internal/store"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// openPostgresTickStore resets the throwaway database named by
// TEST_POSTGRES_DSN and seeds one client that is a member of inbound 10.
func openPostgresTickStore(t *testing.T) (*sql.DB, *store.Store) {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is not set; skipping postgres integration test")
	}
	ctx := context.Background()
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open raw postgres connection: %v", err)
	}
	t.Cleanup(func() { raw.Close() })
	// Serialize against other test packages resetting the same database.
	lockConn, err := raw.Conn(ctx)
	if err != nil {
		t.Fatalf("reserve postgres lock connection: %v", err)
	}
	lockKey := int64(0x58554946_54455354) // XUIFTEST
	if _, err := lockConn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", lockKey); err != nil {
		t.Fatalf("acquire postgres test lock: %v", err)
	}
	t.Cleanup(func() {
		_, _ = lockConn.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", lockKey)
		lockConn.Close()
	})

	st, err := store.OpenPostgres(ctx, dsn, 5*time.Second)
	if err != nil {
		t.Fatalf("open postgres store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	for _, table := range []string{
		"node_client_traffics",
		"client_traffics", "client_inbounds", "clients", "inbounds",
		"xui_factor_rule_client_nodes", "xui_factor_rule_clients", "xui_factor_rules", "xui_factor_scopes",
		"xui_factor_excludes", "xui_factor_overrides", "xui_factor_events", "xui_factor_meta",
		"nodes", "client_global_traffics",
	} {
		if _, err := raw.ExecContext(ctx, "DROP TABLE IF EXISTS "+table); err != nil {
			t.Fatalf("drop table %s: %v", table, err)
		}
	}
	for _, statement := range []string{
		"CREATE TABLE inbounds (id BIGINT PRIMARY KEY)",
		"CREATE TABLE clients (id BIGINT PRIMARY KEY, email TEXT UNIQUE NOT NULL)",
		"CREATE TABLE client_inbounds (client_id BIGINT NOT NULL, inbound_id BIGINT NOT NULL, PRIMARY KEY(client_id, inbound_id))",
		`CREATE TABLE client_traffics (
			id BIGINT PRIMARY KEY,
			inbound_id BIGINT,
			enable BOOLEAN,
			email TEXT UNIQUE NOT NULL,
			up BIGINT,
			down BIGINT,
			expiry_time BIGINT,
			total BIGINT,
			reset BIGINT,
			last_online BIGINT
		)`,
		// The client is a member of inbound 10 while its traffic row points at 99.
		`INSERT INTO clients(id, email) VALUES(1, 'user@example.com')`,
		`INSERT INTO client_inbounds(client_id, inbound_id) VALUES(1, 10)`,
		`INSERT INTO client_traffics(id, inbound_id, enable, email, up, down, expiry_time, total, reset, last_online)
		 VALUES(1, 99, true, 'user@example.com', 100, 200, 0, 0, 0, 0)`,
	} {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatalf("seed postgres schema: %v", err)
		}
	}
	if err := st.EnsureReady(ctx); err != nil {
		t.Fatalf("ensure ready: %v", err)
	}
	return raw, st
}

func postgresTickConfig() config.Config {
	cfg := config.Defaults()
	cfg.BusyTimeout = 5 * time.Second
	cfg.AutoCleanup = false
	return cfg
}

func TestPostgresTickAppliesFactorThroughMembership(t *testing.T) {
	ctx := context.Background()
	raw, st := openPostgresTickStore(t)

	svc := engine.NewWithClock(st, func() time.Time { return time.Unix(1_700_000_000, 0) })
	inboundID := int64(10)
	if _, err := svc.Enable(ctx, engine.EnableRequest{Email: "user@example.com", InboundID: &inboundID, Factor: "2"}); err != nil {
		t.Fatalf("enable through membership: %v", err)
	}
	if _, err := raw.ExecContext(ctx, `UPDATE client_traffics SET up = 110, down = 220 WHERE id = 1`); err != nil {
		t.Fatalf("advance counters: %v", err)
	}

	runner := NewWithClock(st, postgresTickConfig(), nil, nil, func() time.Time { return time.Unix(1_700_000_000, 0) })
	result, err := runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("result = %#v, want one applied factor", result)
	}

	var up, down int64
	if err := raw.QueryRowContext(ctx, `SELECT up, down FROM client_traffics WHERE id = 1`).Scan(&up, &down); err != nil {
		t.Fatalf("read counters: %v", err)
	}
	if up != 120 || down != 240 {
		t.Fatalf("counters = up %d down %d, want 120/240", up, down)
	}
}

func TestPostgresTickDefersClientLockedByPanel(t *testing.T) {
	ctx := context.Background()
	raw, st := openPostgresTickStore(t)

	svc := engine.New(st)
	if _, err := svc.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "2"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if _, err := raw.ExecContext(ctx, `UPDATE client_traffics SET up = 110, down = 220 WHERE id = 1`); err != nil {
		t.Fatalf("advance counters: %v", err)
	}

	// The panel holds an uncommitted traffic write while the tick starts.
	panel, err := raw.Conn(ctx)
	if err != nil {
		t.Fatalf("reserve panel connection: %v", err)
	}
	defer panel.Close()
	if _, err := panel.ExecContext(ctx, "BEGIN"); err != nil {
		t.Fatalf("begin panel write: %v", err)
	}
	if _, err := panel.ExecContext(ctx, `UPDATE client_traffics SET up = up + 100 WHERE email = 'user@example.com'`); err != nil {
		t.Fatalf("panel write: %v", err)
	}

	runner := New(st, postgresTickConfig(), nil, nil)
	type tickOutcome struct {
		result TickResult
		err    error
	}
	done := make(chan tickOutcome, 1)
	go func() {
		result, err := runner.Tick(ctx)
		done <- tickOutcome{result, err}
	}()
	var outcome tickOutcome
	select {
	case outcome = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("tick waited on a row the panel holds")
	}
	if outcome.err != nil || outcome.result.Deferred != 1 || outcome.result.Applied != 0 {
		t.Fatalf("tick while the panel row is locked = %#v, want one deferred client", outcome)
	}
	if _, err := panel.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatalf("commit panel write: %v", err)
	}

	result, err := runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick after the panel commit: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("result = %#v, want the deferred delta applied", result)
	}
	var up, down int64
	if err := raw.QueryRowContext(ctx, `SELECT up, down FROM client_traffics WHERE id = 1`).Scan(&up, &down); err != nil {
		t.Fatalf("read counters: %v", err)
	}
	if up != 320 || down != 240 {
		t.Fatalf("counters = up %d down %d, want 320/240", up, down)
	}
}

func TestPostgresTickDefersDuringPanelMaintenance(t *testing.T) {
	ctx := context.Background()
	raw, st := openPostgresTickStore(t)

	svc := engine.New(st)
	if _, err := svc.Enable(ctx, engine.EnableRequest{Email: "user@example.com", Factor: "2"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if _, err := raw.ExecContext(ctx, `UPDATE client_traffics SET up = 110, down = 220 WHERE id = 1`); err != nil {
		t.Fatalf("advance counters: %v", err)
	}

	const panelMaintenanceKey = int64(0x3378756964626d74)
	panel, err := raw.Conn(ctx)
	if err != nil {
		t.Fatalf("reserve panel connection: %v", err)
	}
	defer panel.Close()
	if _, err := panel.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, panelMaintenanceKey); err != nil {
		t.Fatalf("acquire exclusive maintenance lock: %v", err)
	}

	runner := New(st, postgresTickConfig(), nil, nil)
	if _, err := runner.Tick(ctx); !errors.Is(err, store.ErrPanelMaintenance) {
		t.Fatalf("tick during maintenance = %v, want ErrPanelMaintenance", err)
	}

	var up, down int64
	if err := raw.QueryRowContext(ctx, `SELECT up, down FROM client_traffics WHERE id = 1`).Scan(&up, &down); err != nil {
		t.Fatalf("read counters: %v", err)
	}
	if up != 110 || down != 220 {
		t.Fatalf("counters changed during maintenance: up=%d down=%d", up, down)
	}

	if _, err := panel.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, panelMaintenanceKey); err != nil {
		t.Fatalf("release exclusive maintenance lock: %v", err)
	}

	result, err := runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick after maintenance: %v", err)
	}
	if result.Applied != 1 {
		t.Fatalf("result = %#v, want deferred delta applied after maintenance", result)
	}
	if err := raw.QueryRowContext(ctx, `SELECT up, down FROM client_traffics WHERE id = 1`).Scan(&up, &down); err != nil {
		t.Fatalf("read counters after recovery: %v", err)
	}
	if up != 120 || down != 240 {
		t.Fatalf("counters = up %d down %d, want 120/240", up, down)
	}
}

func TestPostgresTickAppliesPerNodeFactorsAndProtectsSameHostConflicts(t *testing.T) {
	ctx := context.Background()
	raw, st := openPostgresTickStore(t)

	for _, statement := range []string{
		`ALTER TABLE inbounds ADD COLUMN node_id BIGINT`,
		`INSERT INTO inbounds(id, node_id) VALUES(1, NULL), (10, 1), (20, 2)`,
		`CREATE TABLE node_client_traffics (
			id BIGSERIAL PRIMARY KEY,
			node_id BIGINT NOT NULL,
			email TEXT NOT NULL,
			up BIGINT NOT NULL DEFAULT 0,
			down BIGINT NOT NULL DEFAULT 0,
			UNIQUE(node_id, email)
		)`,
		`INSERT INTO clients(id, email) VALUES(2, 'ali@example.com')`,
		`INSERT INTO client_inbounds(client_id, inbound_id) VALUES(2, 1), (2, 10), (2, 20)`,
		`INSERT INTO client_traffics(id, inbound_id, enable, email, up, down, expiry_time, total, reset, last_online)
		 VALUES(2, 10, true, 'ali@example.com', 1000, 1000, 0, 0, 0, 0)`,
		`INSERT INTO node_client_traffics(node_id, email, up, down) VALUES(1, 'user@example.com', 100, 200), (1, 'ali@example.com', 300, 400), (2, 'ali@example.com', 200, 100)`,
	} {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatalf("seed multi-node postgres: %v", err)
		}
	}

	svc := engine.New(st)
	ib10, ib20 := int64(10), int64(20)
	if _, err := svc.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: &ib10}); err != nil {
		t.Fatalf("enable node 1: %v", err)
	}
	if _, err := svc.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: &ib20}); err != nil {
		t.Fatalf("enable node 2: %v", err)
	}

	// user@example.com moves +50/+50 on local (mixed inbounds -> skipped on local) and +20/+30 on node 1 (only inbound 10 -> 2x).
	// ali@example.com moves +50/+50 on local (1x), +100/+200 on node 1 (2x), and +10/+20 on node 2 (3x).
	for _, statement := range []string{
		`UPDATE node_client_traffics SET up = 120, down = 230 WHERE node_id = 1 AND email = 'user@example.com'`,
		`UPDATE client_traffics SET up = 170, down = 280 WHERE id = 1`,
		`UPDATE node_client_traffics SET up = 400, down = 600 WHERE node_id = 1 AND email = 'ali@example.com'`,
		`UPDATE node_client_traffics SET up = 210, down = 120 WHERE node_id = 2 AND email = 'ali@example.com'`,
		`UPDATE client_traffics SET up = 1160, down = 1270 WHERE id = 2`,
	} {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatalf("advance counters: %v", err)
		}
	}

	runner := NewWithClock(st, postgresTickConfig(), nil, nil, func() time.Time { return time.Unix(1_700_000_000, 0) })
	result, err := runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Applied != 2 {
		t.Fatalf("applied = %d, want 2", result.Applied)
	}

	var u1Up, u1Down, u2Up, u2Down int64
	if err := raw.QueryRowContext(ctx, `SELECT up, down FROM client_traffics WHERE id = 1`).Scan(&u1Up, &u1Down); err != nil {
		t.Fatalf("read user1 counters: %v", err)
	}
	// Only node 1 delta (+20/+30) gets factored (+20/+30 extra); local (+50/+50) stays untouched.
	if u1Up != 190 || u1Down != 310 {
		t.Fatalf("user1 counters = up %d down %d, want 190/310", u1Up, u1Down)
	}
	if err := raw.QueryRowContext(ctx, `SELECT up, down FROM client_traffics WHERE id = 2`).Scan(&u2Up, &u2Down); err != nil {
		t.Fatalf("read ali counters: %v", err)
	}
	if u2Up != 1280 || u2Down != 1510 {
		t.Fatalf("ali counters = up %d down %d, want 1280/1510", u2Up, u2Down)
	}
}
