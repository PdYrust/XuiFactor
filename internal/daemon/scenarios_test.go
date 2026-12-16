package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PdYrust/XuiFactor/internal/config"
	"github.com/PdYrust/XuiFactor/internal/engine"
	"github.com/PdYrust/XuiFactor/internal/policy"
	"github.com/PdYrust/XuiFactor/internal/store"
)

type scenarioHarness struct {
	dbPath string
	db     *sql.DB
	store  *store.Store
	engine *engine.Service
	runner *Runner
	clock  time.Time
}

func newScenarioHarness(t *testing.T, withNodes bool) *scenarioHarness {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	db := openTickDB(t, dbPath)

	execTickSQL(t, db, `CREATE TABLE inbounds (
		id INTEGER PRIMARY KEY,
		node_id INTEGER,
		up INTEGER NOT NULL DEFAULT 0,
		down INTEGER NOT NULL DEFAULT 0,
		total INTEGER NOT NULL DEFAULT 0,
		preserve_client_traffic INTEGER NOT NULL DEFAULT 0
	)`)
	execTickSQL(t, db, `ALTER TABLE inbounds ADD COLUMN tag TEXT NOT NULL DEFAULT ''`)
	execTickSQL(t, db, `UPDATE inbounds SET tag = 'inbound-' || id WHERE tag = ''`)
	execTickSQL(t, db, `CREATE TABLE clients (
		id INTEGER PRIMARY KEY,
		email TEXT UNIQUE NOT NULL,
		enable INTEGER NOT NULL DEFAULT 1,
		group_name TEXT NOT NULL DEFAULT '',
		total_gb INTEGER NOT NULL DEFAULT 0
	)`)
	execTickSQL(t, db, `CREATE TABLE client_inbounds (
		client_id INTEGER NOT NULL,
		inbound_id INTEGER NOT NULL,
		PRIMARY KEY(client_id, inbound_id)
	)`)
	execTickSQL(t, db, `CREATE TABLE client_traffics (
		id INTEGER PRIMARY KEY,
		inbound_id INTEGER,
		enable numeric NOT NULL DEFAULT 1,
		email TEXT UNIQUE NOT NULL,
		up INTEGER NOT NULL DEFAULT 0,
		down INTEGER NOT NULL DEFAULT 0,
		expiry_time INTEGER NOT NULL DEFAULT 0,
		total INTEGER NOT NULL DEFAULT 0,
		reset INTEGER NOT NULL DEFAULT 0,
		reset_day INTEGER NOT NULL DEFAULT 0,
		reset_weekday INTEGER NOT NULL DEFAULT 0,
		reset_max INTEGER NOT NULL DEFAULT 0,
		reset_count INTEGER NOT NULL DEFAULT 0,
		last_online INTEGER NOT NULL DEFAULT 0
	)`)
	execTickSQL(t, db, `CREATE TABLE client_groups (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT UNIQUE NOT NULL,
		reset_up INTEGER NOT NULL DEFAULT 0,
		reset_down INTEGER NOT NULL DEFAULT 0
	)`)
	execTickSQL(t, db, `CREATE TABLE client_traffic_windows (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		email TEXT NOT NULL,
		at INTEGER NOT NULL,
		up INTEGER NOT NULL,
		down INTEGER NOT NULL,
		reason TEXT NOT NULL
	)`)
	if withNodes {
		execTickSQL(t, db, `CREATE TABLE nodes (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			enable INTEGER NOT NULL DEFAULT 1
		)`)
		execTickSQL(t, db, `CREATE TABLE client_global_traffics (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			master_guid TEXT NOT NULL,
			email TEXT NOT NULL,
			up INTEGER NOT NULL DEFAULT 0,
			down INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL
		)`)
		execTickSQL(t, db, `CREATE TABLE node_client_traffics (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			node_id INTEGER NOT NULL,
			email TEXT NOT NULL,
			up INTEGER NOT NULL DEFAULT 0,
			down INTEGER NOT NULL DEFAULT 0,
			UNIQUE(node_id, email)
		)`)
	}

	h := &scenarioHarness{
		dbPath: dbPath,
		db:     db,
		clock:  time.Unix(1_700_000_000, 0),
	}
	t.Cleanup(func() {
		if h.store != nil {
			_ = h.store.Close()
		}
		_ = db.Close()
	})
	h.open(t)
	return h
}

func (h *scenarioHarness) open(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if h.store != nil {
		_ = h.store.Close()
	}
	cfg := config.Defaults()
	cfg.DatabasePath = h.dbPath
	cfg.BusyTimeout = time.Second
	cfg.PollInterval = time.Second
	cfg.AutoCleanup = false

	st, err := store.Open(ctx, h.dbPath, cfg.BusyTimeout)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := st.EnsureReady(ctx); err != nil {
		_ = st.Close()
		t.Fatalf("ensure ready: %v", err)
	}
	h.store = st
	h.engine = engine.NewWithClock(st, func() time.Time { return h.clock })
	h.runner = NewWithClock(st, cfg, nil, nil, func() time.Time { return h.clock })
}

func (h *scenarioHarness) addInbound(t *testing.T, id int64, nodeID *int64) {
	t.Helper()
	execTickSQL(t, h.db, `INSERT INTO inbounds(id, node_id, tag) VALUES(?, ?, ?)`, id, nodeID, fmt.Sprintf("inbound-%d", id))
}

func (h *scenarioHarness) addNode(t *testing.T, id int64, name string) {
	t.Helper()
	execTickSQL(t, h.db, `INSERT INTO nodes(id, name, enable) VALUES(?, ?, 1)`, id, name)
}

func (h *scenarioHarness) addClient(t *testing.T, id int64, email string, up, down, total int64, group string, inbounds ...int64) {
	t.Helper()
	execTickSQL(t, h.db, `INSERT INTO clients(id, email, enable, group_name, total_gb) VALUES(?, ?, 1, ?, ?)`, id, email, group, total)
	firstInb := int64(0)
	if len(inbounds) > 0 {
		firstInb = inbounds[0]
	}
	execTickSQL(t, h.db, `INSERT INTO client_traffics(id, inbound_id, enable, email, up, down, total) VALUES(?, ?, 1, ?, ?, ?, ?)`, id, firstInb, email, up, down, total)
	for _, ib := range inbounds {
		execTickSQL(t, h.db, `INSERT INTO client_inbounds(client_id, inbound_id) VALUES(?, ?)`, id, ib)
	}
}

func (h *scenarioHarness) setTotal(t *testing.T, id, up, down int64) {
	t.Helper()
	execTickSQL(t, h.db, `UPDATE client_traffics SET up = ?, down = ? WHERE id = ?`, up, down, id)
}

func (h *scenarioHarness) setNode(t *testing.T, nodeID int64, email string, up, down int64) {
	t.Helper()
	execTickSQL(t, h.db, `INSERT INTO node_client_traffics(node_id, email, up, down) VALUES(?, ?, ?, ?)
		ON CONFLICT(node_id, email) DO UPDATE SET up = excluded.up, down = excluded.down`, nodeID, email, up, down)
}

func (h *scenarioHarness) assertTotal(t *testing.T, id, wantUp, wantDown int64) {
	t.Helper()
	var up, down int64
	if err := h.db.QueryRow(`SELECT up, down FROM client_traffics WHERE id = ?`, id).Scan(&up, &down); err != nil {
		t.Fatalf("read total id=%d: %v", id, err)
	}
	if up != wantUp || down != wantDown {
		t.Fatalf("client id=%d counters = (%d, %d), want (%d, %d)", id, up, down, wantUp, wantDown)
	}
	// Verify SQLite kept INTEGER affinity (never promoted to REAL).
	var upType, downType string
	if err := h.db.QueryRow(`SELECT typeof(up), typeof(down) FROM client_traffics WHERE id = ?`, id).Scan(&upType, &downType); err != nil {
		t.Fatalf("read typeof id=%d: %v", id, err)
	}
	if upType != "integer" || downType != "integer" {
		t.Fatalf("client id=%d SQLite types = (%s, %s), want (integer, integer)", id, upType, downType)
	}
}

func i64ptr(v int64) *int64 { return &v }

func TestScenarioStandaloneSingleInboundFullLifecycle(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, false)
	h.addInbound(t, 1, nil)
	h.addClient(t, 1, "ali@example.com", 100, 200, 10_000, "", 1)

	// Factor 1.25: +3/+3 -> +0.75/+0.75 -> extra 0/0, rem 750000/750000 (baselined).
	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "ali@example.com", Factor: "1.25"}); err != nil {
		t.Fatalf("enable 1.25: %v", err)
	}
	h.setTotal(t, 1, 103, 203)
	res, err := h.runner.Tick(ctx)
	if err != nil || res.Baselined != 1 || res.Applied != 0 {
		t.Fatalf("tick 1 = %#v, err=%v; want baselined 1", res, err)
	}
	h.assertTotal(t, 1, 103, 203)

	// +1/+1 -> rem+delta = 1_750_000/1_750_000 -> extra +1/+1, rem 750000/750000.
	h.setTotal(t, 1, 104, 204)
	res, err = h.runner.Tick(ctx)
	if err != nil || res.Applied != 1 {
		t.Fatalf("tick 2 = %#v, err=%v; want applied 1", res, err)
	}
	h.assertTotal(t, 1, 105, 205)

	// Pause -> traffic during pause is never factored when resumed.
	if _, err := h.engine.Pause(ctx, engine.RuleSelector{Email: "ali@example.com"}); err != nil {
		t.Fatalf("pause: %v", err)
	}
	h.setTotal(t, 1, 205, 308)
	if res, err := h.runner.Tick(ctx); err != nil || res.ActiveClients != 0 {
		t.Fatalf("paused tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 205, 308)

	// Resume (still factor 1.25) -> refreshes baseline to 205/308.
	if _, err := h.engine.Resume(ctx, engine.RuleSelector{Email: "ali@example.com"}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	h.setTotal(t, 1, 209, 312) // +4/+4 @ 1.25 -> extra +1/+1 -> 210/313
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("resumed tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 210, 313)

	// Disable -> subsequent traffic counted 1x, previously factored stays.
	if _, err := h.engine.Disable(ctx, engine.RuleSelector{Email: "ali@example.com"}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	h.setTotal(t, 1, 220, 323)
	if res, err := h.runner.Tick(ctx); err != nil || res.ActiveClients != 0 {
		t.Fatalf("disabled tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 220, 323)
}

func TestScenarioStandaloneMultiInboundSharedEmailAllPolicies(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, false)
	h.addInbound(t, 1, nil)
	h.addInbound(t, 2, nil)
	h.addInbound(t, 3, nil)
	h.addInbound(t, 4, nil)

	// reza: inbound 1 only (factor 2)
	// same: inbound 1 (factor 2) + inbound 3 (factor 2) -> uniform factor 2
	// mixed: inbound 1 (factor 2) + inbound 2 (no factor)
	// diff: inbound 1 (factor 2) + inbound 4 (factor 4)
	h.addClient(t, 1, "reza@example.com", 100, 100, 0, "", 1)
	h.addClient(t, 2, "same@example.com", 100, 100, 0, "", 1, 3)
	h.addClient(t, 3, "mixed@example.com", 100, 100, 0, "", 1, 2)
	h.addClient(t, 4, "diff@example.com", 100, 100, 0, "", 1, 4)

	h.runner.cfg.MultiInboundPolicy = config.MultiInboundSkip
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(1)}); err != nil {
		t.Fatalf("enable ib1: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(3)}); err != nil {
		t.Fatalf("enable ib3: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "4", InboundID: i64ptr(4)}); err != nil {
		t.Fatalf("enable ib4: %v", err)
	}

	// Advance all 4 clients by +10/+20.
	for id := int64(1); id <= 4; id++ {
		h.setTotal(t, id, 110, 120)
	}
	res, err := h.runner.Tick(ctx)
	if err != nil {
		t.Fatalf("tick skip: %v", err)
	}
	// reza (1) and same (2) get 2x; mixed (3) and diff (4) are protected under skip.
	if res.Applied != 2 {
		t.Fatalf("applied = %d, want 2", res.Applied)
	}
	h.assertTotal(t, 1, 120, 140)
	h.assertTotal(t, 2, 120, 140)
	h.assertTotal(t, 3, 110, 120)
	h.assertTotal(t, 4, 110, 120)

	// Explicit override resolves mixed (id=3) to 1.5x; exclude keeps it 1x.
	if _, err := h.engine.Override(ctx, engine.OverrideRequest{Email: "mixed@example.com", InboundID: i64ptr(1), Factor: "1.5"}); err != nil {
		t.Fatalf("override mixed: %v", err)
	}
	h.setTotal(t, 3, 120, 140) // +10/+20 -> factor 1.5 -> +5/+10 -> 125/150
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("tick override = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 3, 125, 150)

	// Explicit exclude on diff (id=4) keeps it 1x even under max policy.
	if _, err := h.engine.Exclude(ctx, engine.ExcludeRequest{Email: "diff@example.com", InboundID: i64ptr(1)}); err != nil {
		t.Fatalf("exclude diff: %v", err)
	}
	h.runner.cfg.MultiInboundPolicy = config.MultiInboundMax
	h.setTotal(t, 4, 200, 300)
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick excluded diff: %v", err)
	}
	h.assertTotal(t, 4, 200, 300)
}

func TestScenarioStandaloneDetachedReattachAndRecreate(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, false)
	h.addInbound(t, 1, nil)
	h.addClient(t, 1, "ali@example.com", 100, 200, 0, "", 1)

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "ali@example.com", Factor: "2"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	// Normal increment.
	h.setTotal(t, 1, 110, 220)
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	h.assertTotal(t, 1, 120, 240)

	// Detach from all inbounds while client_traffics remains -> reconcile orphans the single rule.
	execTickSQL(t, h.db, `DELETE FROM client_inbounds WHERE client_id = 1`)
	h.setTotal(t, 1, 130, 260)
	res, err := h.runner.Tick(ctx)
	if err != nil || res.Reconciled != 1 || res.Applied != 0 {
		t.Fatalf("detached tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 130, 260)

	// Re-attach to inbound 1 and re-enable -> baseline starts from 130/260 (detached traffic not factored).
	execTickSQL(t, h.db, `INSERT INTO client_inbounds(client_id, inbound_id) VALUES(1, 1)`)
	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "ali@example.com", Factor: "3"}); err != nil {
		t.Fatalf("re-enable after reattach: %v", err)
	}
	h.setTotal(t, 1, 140, 270) // +10/+10 -> 3x -> +20/+20 -> 160/290
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("reattached tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 160, 290)

	// Delete and recreate under the same email with new traffic_id=2 -> relinks and rebaselines.
	execTickSQL(t, h.db, `DELETE FROM client_inbounds WHERE client_id = 1`)
	execTickSQL(t, h.db, `DELETE FROM clients WHERE id = 1`)
	execTickSQL(t, h.db, `DELETE FROM client_traffics WHERE id = 1`)
	h.addClient(t, 2, "ali@example.com", 500, 600, 0, "", 1)
	if res, err := h.runner.Tick(ctx); err != nil || res.Reconciled != 1 || res.Applied != 0 {
		t.Fatalf("recreated tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 2, 500, 600)

	h.setTotal(t, 2, 510, 610) // +10/+10 -> 3x -> 530/630
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("post-recreate apply tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 2, 530, 630)

	// Rename email on the same row -> treated as a different client, old single rule orphaned.
	execTickSQL(t, h.db, `UPDATE clients SET email = 'ali-new@example.com' WHERE id = 2`)
	execTickSQL(t, h.db, `UPDATE client_traffics SET email = 'ali-new@example.com', up = 540, down = 640 WHERE id = 2`)
	if res, err := h.runner.Tick(ctx); err != nil || res.Reconciled != 1 || res.Applied != 0 {
		t.Fatalf("renamed tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 2, 540, 640)
}

func TestScenarioStandaloneAutoRenewResetAndAllReset(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, false)
	h.addInbound(t, 1, nil)
	h.addClient(t, 1, "ali@example.com", 100, 200, 0, "", 1)
	h.addClient(t, 2, "reza@example.com", 50, 50, 0, "", 1)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "5"}); err != nil {
		t.Fatalf("enable-all: %v", err)
	}
	h.setTotal(t, 1, 110, 220)
	h.setTotal(t, 2, 60, 70)
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	h.assertTotal(t, 1, 150, 300)
	h.assertTotal(t, 2, 100, 150)

	// Auto-renew zeroes ali and archives closed window.
	execTickSQL(t, h.db, `INSERT INTO client_traffic_windows(email, at, up, down, reason) VALUES('ali@example.com', 1700000000000, 150, 300, 'renew')`)
	h.setTotal(t, 1, 0, 0)
	h.setTotal(t, 2, 0, 0) // ResetAllTraffics zeroes everyone.
	res, err := h.runner.Tick(ctx)
	if err != nil || res.Rebaselined != 2 || res.Applied != 0 {
		t.Fatalf("post-reset tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 0, 0)
	h.assertTotal(t, 2, 0, 0)

	// Next traffic starts cleanly from 0.
	h.setTotal(t, 1, 10, 20)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("post-reset apply tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 50, 100)
}

func TestScenarioStandaloneGroupsAndTrafficWindows(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, false)
	h.addInbound(t, 1, nil)
	execTickSQL(t, h.db, `INSERT INTO client_groups(name, reset_up, reset_down) VALUES('vip', 100, 200)`)
	h.addClient(t, 1, "vip@example.com", 100, 200, 0, "vip", 1)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", LimitedOnly: false}); err != nil {
		t.Fatalf("enable-all: %v", err)
	}
	h.setTotal(t, 1, 250, 500) // +150/+300 -> 2x -> 400/800
	if _, err := h.runner.Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	h.assertTotal(t, 1, 400, 800)

	// Mirror 3x-ui's sumGroupTraffic query directly.
	var groupUp, groupDown int64
	if err := h.db.QueryRow(`
		SELECT COALESCE(ct.up, 0), COALESCE(ct.down, 0)
		FROM clients c LEFT JOIN client_traffics ct ON ct.email = c.email
		WHERE c.group_name = 'vip'
	`).Scan(&groupUp, &groupDown); err != nil {
		t.Fatalf("group query: %v", err)
	}
	// Group usage = (400 - 100) = 300 up, (800 - 200) = 600 down (includes factored bytes).
	if groupUp != 400 || groupDown != 800 {
		t.Fatalf("group counters = %d/%d, want 400/800", groupUp, groupDown)
	}
}

func TestScenarioMasterLocalOnlyWithNodesTable(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addInbound(t, 1, nil)
	h.addInbound(t, 10, i64ptr(1))
	h.addClient(t, 1, "local@example.com", 100, 200, 0, "", 1)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: i64ptr(1)}); err != nil {
		t.Fatalf("enable local: %v", err)
	}
	h.setTotal(t, 1, 150, 250)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 250, 350)
}

func TestScenarioMasterTwoNodesOneIdle(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addNode(t, 2, "fr-2")
	h.addInbound(t, 10, i64ptr(1))
	h.addInbound(t, 20, i64ptr(2))
	h.addClient(t, 1, "ali@example.com", 100, 100, 0, "", 10, 20)
	h.setNode(t, 1, "ali@example.com", 100, 100)
	h.setNode(t, 2, "ali@example.com", 0, 0)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable node 1: %v", err)
	}
	// Only Node 1 moves +50/+80; Node 2 stays at 0/0.
	h.setNode(t, 1, "ali@example.com", 150, 180)
	h.setTotal(t, 1, 150, 180)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 200, 260)
}

func TestScenarioMasterAndTwoNodesSharedEmailDifferentFactors(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addNode(t, 2, "fr-2")
	h.addInbound(t, 1, nil)        // local factor 1.5
	h.addInbound(t, 10, i64ptr(1)) // node 1 factor 1.25
	h.addInbound(t, 20, i64ptr(2)) // node 2 factor 3
	h.addClient(t, 1, "ali@example.com", 1000, 1000, 0, "", 1, 10, 20)
	h.setNode(t, 1, "ali@example.com", 200, 200)
	h.setNode(t, 2, "ali@example.com", 300, 300)

	for _, sc := range []struct {
		ib     int64
		factor string
	}{
		{1, "1.5"},
		{10, "1.25"},
		{20, "3"},
	} {
		if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: sc.factor, InboundID: i64ptr(sc.ib)}); err != nil {
			t.Fatalf("enable ib %d: %v", sc.ib, err)
		}
	}

	// Tick 1: local +3/+7 (1.5x -> rem 500k/500k, extra +1/+3); node1 +4/+4 (1.25x -> extra +1/+1); node2 +2/+2 (3x -> extra +4/+4).
	// Raw delta: +9/+13 -> total 1009/1013; total extra = +6/+8 -> 1015/1021.
	h.setNode(t, 1, "ali@example.com", 204, 204)
	h.setNode(t, 2, "ali@example.com", 302, 302)
	h.setTotal(t, 1, 1009, 1013)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("tick 1 = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 1015, 1021)

	// Tick 2: local +1/+1 (1.5x + rem 500k -> extra +1/+1, rem 0/0); node1 +4/+4 (+rem 0 -> extra +1/+1); node2 +1/+1 (3x -> extra +2/+2).
	// Raw delta: +6/+6 -> 1021/1027; total extra = +4/+4 -> 1025/1031.
	h.setNode(t, 1, "ali@example.com", 208, 208)
	h.setNode(t, 2, "ali@example.com", 303, 303)
	h.setTotal(t, 1, 1021, 1027)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("tick 2 = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 1025, 1031)

	// Tick 3: only node 2 moves +10/+20 -> 3x -> extra +20/+40 -> 1055/1091.
	h.setNode(t, 2, "ali@example.com", 313, 323)
	h.setTotal(t, 1, 1035, 1051)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("tick 3 = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 1055, 1091)
}

func TestScenarioMasterNodeWithMultipleInboundsSameNodeConflict(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addNode(t, 2, "fr-2")
	h.addInbound(t, 1, nil)        // local: factor 2
	h.addInbound(t, 10, i64ptr(1)) // node 1 ib 10: factor 2
	h.addInbound(t, 11, i64ptr(1)) // node 1 ib 11: no factor (same node as ib 10!)
	h.addInbound(t, 20, i64ptr(2)) // node 2 ib 20: factor 3
	h.addClient(t, 1, "ali@example.com", 1000, 1000, 0, "", 1, 10, 11, 20)
	h.setNode(t, 1, "ali@example.com", 200, 200)
	h.setNode(t, 2, "ali@example.com", 300, 300)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(1)}); err != nil {
		t.Fatalf("enable local: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable node 1 ib10: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: i64ptr(20)}); err != nil {
		t.Fatalf("enable node 2 ib20: %v", err)
	}

	// Traffic: local +50/+50 (2x -> +50/+50), node1 +100/+100 (ib10=2 vs ib11=1 -> SKIPPED!), node2 +10/+20 (3x -> +20/+40).
	// Raw delta: +160/+170 -> 1160/1170; extra = +70/+90 -> 1230/1260.
	h.setNode(t, 1, "ali@example.com", 300, 300)
	h.setNode(t, 2, "ali@example.com", 310, 320)
	h.setTotal(t, 1, 1160, 1170)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 1230, 1260)

	// Verify node 1 conflict was audited.
	var count int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM xui_factor_events WHERE event_type = ? AND message LIKE '%node:1%'`, store.EventScopeSkip).Scan(&count); err != nil {
		t.Fatalf("count node1 skip events: %v", err)
	}
	if count != 1 {
		t.Fatalf("node 1 conflict skip events = %d, want 1", count)
	}
}

func TestScenarioMasterGlobalScopeAndPerNodeOverride(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addNode(t, 2, "fr-2")
	h.addInbound(t, 1, nil)        // local: global 5x
	h.addInbound(t, 10, i64ptr(1)) // node 1: overridden by node 1 scope 2x
	h.addInbound(t, 20, i64ptr(2)) // node 2: global 5x
	h.addClient(t, 1, "ali@example.com", 1000, 1000, 0, "", 1, 10, 20)
	h.setNode(t, 1, "ali@example.com", 200, 200)
	h.setNode(t, 2, "ali@example.com", 300, 300)

	// Enable global 5x, then single-user rule on node 1 with 2x.
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "5"}); err != nil {
		t.Fatalf("enable global: %v", err)
	}
	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "ali@example.com", InboundID: i64ptr(10), Factor: "2"}); err != nil {
		t.Fatalf("enable node 1 single 2x: %v", err)
	}

	// Tick 1: local +10/+10 (5x -> +40/+40), node1 +100/+100 (2x -> +100/+100), node2 +10/+10 (5x -> +40/+40).
	// Raw: +120/+120 -> 1120/1120; extra = +180/+180 -> 1300/1300.
	h.setNode(t, 1, "ali@example.com", 300, 300)
	h.setNode(t, 2, "ali@example.com", 310, 310)
	h.setTotal(t, 1, 1120, 1120)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("tick 1 = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 1300, 1300)

	// Disable node 1 single rule -> global 5x takes over node 1 from its refreshed baseline 300/300 (no retroactive factoring!).
	if _, err := h.engine.Disable(ctx, engine.RuleSelector{Email: "ali@example.com", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("disable node 1 single: %v", err)
	}
	// Tick 2: node 1 moves +10/+10 (1300->1310) -> global 5x -> +40/+40 -> 1350/1350.
	h.setNode(t, 1, "ali@example.com", 310, 310)
	h.setTotal(t, 1, 1310, 1310)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("tick 2 = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 1350, 1350)
}

func TestScenarioMasterAdoptSingleUserRuleIntoNodeScope(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addNode(t, 2, "fr-2")
	h.addInbound(t, 10, i64ptr(1))
	h.addInbound(t, 20, i64ptr(2))
	h.addClient(t, 1, "ali@example.com", 1000, 1000, 0, "", 10, 20)
	h.setNode(t, 1, "ali@example.com", 200, 200)
	h.setNode(t, 2, "ali@example.com", 300, 300)

	// Single rule on node 1 (2x), then persistent scope on node 2 (3x) -> node 1 rule must NOT be orphaned.
	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "ali@example.com", InboundID: i64ptr(10), Factor: "2"}); err != nil {
		t.Fatalf("enable single node 1: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: i64ptr(20)}); err != nil {
		t.Fatalf("enable scope node 2: %v", err)
	}
	if res, err := h.runner.Tick(ctx); err != nil || res.Reconciled != 0 {
		t.Fatalf("reconcile tick = %#v, err=%v; node 1 rule must survive beside node 2 scope", res, err)
	}

	h.setNode(t, 1, "ali@example.com", 210, 220)
	h.setNode(t, 2, "ali@example.com", 305, 310)
	h.setTotal(t, 1, 1015, 1030)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("apply tick = %#v, err=%v", res, err)
	}
	// Node 1 (+10/+20 @ 2x -> +10/+20) + Node 2 (+5/+10 @ 3x -> +10/+20) = +20/+40 -> 1035/1070.
	h.assertTotal(t, 1, 1035, 1070)
}

func TestScenarioMasterLimitedOnlyScopeAcrossNodes(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addInbound(t, 10, i64ptr(1))
	h.addClient(t, 1, "limited@example.com", 100, 100, 5_000, "", 10)
	h.addClient(t, 2, "unlimited@example.com", 100, 100, 0, "", 10)
	h.setNode(t, 1, "limited@example.com", 100, 100)
	h.setNode(t, 1, "unlimited@example.com", 100, 100)

	res, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(10), LimitedOnly: true})
	if err != nil || res.Matched != 1 || res.Changed != 1 {
		t.Fatalf("enable limited = %#v, err=%v", res, err)
	}
	h.setNode(t, 1, "limited@example.com", 200, 200)
	h.setTotal(t, 1, 200, 200)
	h.setNode(t, 1, "unlimited@example.com", 500, 500)
	h.setTotal(t, 2, 500, 500)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 300, 300)
	h.assertTotal(t, 2, 500, 500)
}

func TestScenarioMasterFirstTrafficOnNewNode(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addInbound(t, 1, nil)
	h.addInbound(t, 10, i64ptr(1))
	h.addClient(t, 1, "ali@example.com", 1000, 1000, 0, "", 1, 10)
	// Node 1 has no node_client_traffics row yet.

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable node 1: %v", err)
	}
	// First connection on node 1 moves 40/60; local idle. Total 1040/1060.
	h.setNode(t, 1, "ali@example.com", 40, 60)
	h.setTotal(t, 1, 1040, 1060)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 1080, 1120)
}

func TestScenarioMasterNewInboundSeedingSafetyCap(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addInbound(t, 1, nil)
	h.addInbound(t, 10, i64ptr(1))
	h.addClient(t, 1, "ali@example.com", 1000, 1000, 0, "", 1, 10)
	// Pre-seeded node counter from an adopted inbound (client_traffics did NOT move).
	h.setNode(t, 1, "ali@example.com", 5000, 5000)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable node 1: %v", err)
	}
	// Fresh adopted inbound jumps node_client_traffics to 6000/6000 while client_traffics stays at 1000/1000.
	h.setNode(t, 1, "ali@example.com", 6000, 6000)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 0 {
		t.Fatalf("adopted seed tick = %#v, err=%v; want applied 0", res, err)
	}
	h.assertTotal(t, 1, 1000, 1000)

	// Next real traffic +50/+50 on node 1 is factored accurately from 6000/6000.
	h.setNode(t, 1, "ali@example.com", 6050, 6050)
	h.setTotal(t, 1, 1050, 1050)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("post-seed tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 1100, 1100)
}

func TestScenarioMasterSingleClientResetClearsNodes(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addNode(t, 2, "fr-2")
	h.addInbound(t, 10, i64ptr(1))
	h.addInbound(t, 20, i64ptr(2))
	h.addClient(t, 1, "ali@example.com", 1000, 1000, 0, "", 10, 20)
	h.setNode(t, 1, "ali@example.com", 400, 400)
	h.setNode(t, 2, "ali@example.com", 600, 600)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable node 1: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: i64ptr(20)}); err != nil {
		t.Fatalf("enable node 2: %v", err)
	}

	// 3x-ui Master client reset zeroes client_traffics and deletes node_client_traffics rows.
	execTickSQL(t, h.db, `UPDATE client_traffics SET up = 0, down = 0 WHERE id = 1`)
	execTickSQL(t, h.db, `DELETE FROM node_client_traffics WHERE email = 'ali@example.com'`)
	if res, err := h.runner.Tick(ctx); err != nil || res.Rebaselined != 1 || res.Applied != 0 {
		t.Fatalf("reset tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 0, 0)

	// Both nodes accrue fresh traffic: node 1 +10/+20 (2x -> +10/+20), node 2 +5/+10 (3x -> +10/+20).
	h.setNode(t, 1, "ali@example.com", 10, 20)
	h.setNode(t, 2, "ali@example.com", 5, 10)
	h.setTotal(t, 1, 15, 30)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("post-reset tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 35, 70)
}

func TestScenarioMasterPartialNodeReset(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addNode(t, 2, "fr-2")
	h.addInbound(t, 1, nil)
	h.addInbound(t, 10, i64ptr(1))
	h.addInbound(t, 20, i64ptr(2))
	h.addClient(t, 1, "ali@example.com", 1000, 1000, 0, "", 1, 10, 20)
	h.setNode(t, 1, "ali@example.com", 500, 500)
	h.setNode(t, 2, "ali@example.com", 300, 300)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable node 1: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: i64ptr(20)}); err != nil {
		t.Fatalf("enable node 2: %v", err)
	}

	// Node 1 resets alone to 20/30 while Node 2 advances to 350/360 and Local stays at 200/200 (client total still rises 1000 -> 570/590).
	h.setNode(t, 1, "ali@example.com", 20, 30)
	h.setNode(t, 2, "ali@example.com", 350, 360)
	h.setTotal(t, 1, 1070, 1090) // raw delta +70/+90; sumNode = 70+50=120 up, 30+60=90 dn -> capped proportionally so local never goes negative.
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("partial reset tick = %#v, err=%v", res, err)
	}
	// Next tick after partial reset has clean baselines (node 1 = 20/30, node 2 = 350/360, total = factored).
	var curUp, curDown int64
	if err := h.db.QueryRow(`SELECT up, down FROM client_traffics WHERE id = 1`).Scan(&curUp, &curDown); err != nil {
		t.Fatalf("read counters: %v", err)
	}
	// Now only node 1 moves +10/+20 (2x -> +10/+20) and local moves +5/+5 (1x -> +0/+0).
	h.setNode(t, 1, "ali@example.com", 30, 50)
	h.setTotal(t, 1, curUp+15, curDown+25)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("post-partial-reset tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, curUp+25, curDown+45)
}

func TestScenarioMasterClientDetachedFromOneNode(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addNode(t, 2, "fr-2")
	h.addInbound(t, 10, i64ptr(1))
	h.addInbound(t, 20, i64ptr(2))
	h.addClient(t, 1, "ali@example.com", 1000, 1000, 0, "", 10, 20)
	h.setNode(t, 1, "ali@example.com", 200, 200)
	h.setNode(t, 2, "ali@example.com", 300, 300)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable node 1: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: i64ptr(20)}); err != nil {
		t.Fatalf("enable node 2: %v", err)
	}

	// Detach from node 1 and delete its baseline row; node 2 moves +10/+20 (3x -> +20/+40).
	execTickSQL(t, h.db, `DELETE FROM client_inbounds WHERE client_id = 1 AND inbound_id = 10`)
	execTickSQL(t, h.db, `DELETE FROM node_client_traffics WHERE node_id = 1 AND email = 'ali@example.com'`)
	h.setNode(t, 2, "ali@example.com", 310, 320)
	h.setTotal(t, 1, 1010, 1020)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("detach tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 1030, 1060)

	// Saved node 1 baseline must have been pruned.
	var n1Saved int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM xui_factor_rule_client_nodes WHERE node_id = 1`).Scan(&n1Saved); err != nil {
		t.Fatalf("count saved node 1: %v", err)
	}
	if n1Saved != 0 {
		t.Fatalf("stale node 1 baselines remaining = %d, want 0", n1Saved)
	}

	// Re-attach to node 1 with pre-existing 900/900; seeding safety cap prevents retroactive factoring.
	execTickSQL(t, h.db, `INSERT INTO client_inbounds(client_id, inbound_id) VALUES(1, 10)`)
	h.setNode(t, 1, "ali@example.com", 900, 900)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 0 {
		t.Fatalf("reattach seed tick = %#v, err=%v; want applied 0", res, err)
	}
	h.assertTotal(t, 1, 1030, 1060)

	// Next traffic on node 1 +10/+10 -> 2x -> +10/+10 -> 1050/1080.
	h.setNode(t, 1, "ali@example.com", 910, 910)
	h.setTotal(t, 1, 1040, 1070)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("post-reattach tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 1050, 1080)
}

func TestScenarioMasterClientRecreatedSameEmail(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addNode(t, 2, "fr-2")
	h.addInbound(t, 10, i64ptr(1))
	h.addInbound(t, 20, i64ptr(2))
	h.addClient(t, 1, "ali@example.com", 1000, 1000, 0, "", 10, 20)
	h.setNode(t, 1, "ali@example.com", 200, 200)
	h.setNode(t, 2, "ali@example.com", 300, 300)

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "ali@example.com", Factor: "2"}); err != nil {
		t.Fatalf("enable: %v", err)
	}

	// Delete client everywhere and recreate with same email and new ids.
	execTickSQL(t, h.db, `DELETE FROM client_inbounds WHERE client_id = 1`)
	execTickSQL(t, h.db, `DELETE FROM clients WHERE id = 1`)
	execTickSQL(t, h.db, `DELETE FROM client_traffics WHERE id = 1`)
	execTickSQL(t, h.db, `DELETE FROM node_client_traffics WHERE email = 'ali@example.com'`)

	h.addClient(t, 2, "ali@example.com", 400, 500, 0, "", 10, 20)
	h.setNode(t, 1, "ali@example.com", 100, 150)
	h.setNode(t, 2, "ali@example.com", 250, 300)

	if res, err := h.runner.Tick(ctx); err != nil || res.Reconciled != 1 || res.Applied != 0 {
		t.Fatalf("recreate reconcile tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 2, 400, 500)

	// Fresh traffic +20/+30 on node 1 and +10/+10 on node 2 -> 2x -> +30/+40 -> 460/580.
	h.setNode(t, 1, "ali@example.com", 120, 180)
	h.setNode(t, 2, "ali@example.com", 260, 310)
	h.setTotal(t, 2, 430, 540)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("post-recreate tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 2, 460, 580)
}

func TestScenarioMasterClientRenamed(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addInbound(t, 10, i64ptr(1))
	h.addClient(t, 1, "old@example.com", 100, 200, 0, "", 10)
	h.setNode(t, 1, "old@example.com", 100, 200)

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "old@example.com", InboundID: i64ptr(10), Factor: "2"}); err != nil {
		t.Fatalf("enable old: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable scope node 1: %v", err)
	}

	// Rename email in clients, client_traffics, and node_client_traffics.
	execTickSQL(t, h.db, `UPDATE clients SET email = 'new@example.com' WHERE id = 1`)
	execTickSQL(t, h.db, `UPDATE client_traffics SET email = 'new@example.com', up = 110, down = 220 WHERE id = 1`)
	execTickSQL(t, h.db, `UPDATE node_client_traffics SET email = 'new@example.com', up = 110, down = 220 WHERE node_id = 1`)

	// Tick 1: old single rule is orphaned; scope enrolls new@example.com at 110/220 and node 110/220.
	if res, err := h.runner.Tick(ctx); err != nil || res.Reconciled != 1 || res.Enrolled != 1 {
		t.Fatalf("rename tick 1 = %#v, err=%v", res, err)
	}
	// Tick 2: +10/+20 on node 1 -> scope 3x -> +20/+40 -> 140/280.
	h.setNode(t, 1, "new@example.com", 120, 240)
	h.setTotal(t, 1, 120, 240)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("rename tick 2 = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 140, 280)
}

func TestScenarioMasterUpgradeFromPreviousVersionSeedsOnce(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addInbound(t, 10, i64ptr(1))
	h.addClient(t, 1, "ali@example.com", 1000, 1000, 0, "", 10)
	h.setNode(t, 1, "ali@example.com", 400, 500)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable node 1: %v", err)
	}

	// Simulate upgrading from v0.6.0/v0.6.1: drop node baseline table and reset meta flag.
	execTickSQL(t, h.db, `DROP TABLE xui_factor_rule_client_nodes`)
	execTickSQL(t, h.db, `DELETE FROM xui_factor_meta WHERE key = 'node_baselines_seeded'`)
	h.open(t)

	// Idle tick after upgrade must NOT retroactively factor the 400/500 node baseline.
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 0 {
		t.Fatalf("upgrade idle tick = %#v, err=%v; want applied 0", res, err)
	}
	h.assertTotal(t, 1, 1000, 1000)

	// New traffic +50/+80 on node 1 gets factored accurately (+50/+80).
	h.setNode(t, 1, "ali@example.com", 450, 580)
	h.setTotal(t, 1, 1050, 1080)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("post-upgrade tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 1100, 1160)
}

func TestScenarioManagedNodeRefusedAndMasterDownRecovery(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addInbound(t, 10, nil)
	h.addClient(t, 1, "ali@example.com", 100, 200, 0, "", 10)

	if _, err := h.engine.Enable(ctx, engine.EnableRequest{Email: "ali@example.com", Factor: "2"}); err != nil {
		t.Fatalf("enable: %v", err)
	}
	// Master pushed 5 minutes ago -> ticks must be refused.
	execTickSQL(t, h.db, `INSERT INTO client_global_traffics(master_guid, email, up, down, updated_at)
		VALUES('master-1', 'ali@example.com', 500, 500, ?)`, h.clock.Add(-5*time.Minute).UnixMilli())
	h.setTotal(t, 1, 110, 220)
	if _, err := h.runner.Tick(ctx); !errors.Is(err, ErrManagedPanel) {
		t.Fatalf("managed node tick = %v, want ErrManagedPanel", err)
	}
	h.assertTotal(t, 1, 110, 220)

	// With factor_on_managed_node = true, ticks run on the node.
	h.runner.cfg.FactorOnManagedNode = true
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("factor_on_managed_node tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 120, 240)

	// Or once master stops pushing for >24h, normal factoring resumes automatically.
	h.runner.cfg.FactorOnManagedNode = false
	execTickSQL(t, h.db, `UPDATE client_global_traffics SET updated_at = ?`, h.clock.Add(-25*time.Hour).UnixMilli())
	h.setTotal(t, 1, 130, 260)
	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 1 {
		t.Fatalf("post-master-down tick = %#v, err=%v", res, err)
	}
	h.assertTotal(t, 1, 140, 280)
}

func TestScenarioTrafficMaxCapOnMasterNode(t *testing.T) {
	ctx := context.Background()
	const trafficMax = int64(9_000_000_000_000_000_000)

	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addInbound(t, 10, i64ptr(1))
	h.addClient(t, 1, "whale@example.com", trafficMax-200, 50, 0, "", 10)
	h.addClient(t, 2, "normal@example.com", 100, 200, 0, "", 10)
	h.setNode(t, 1, "whale@example.com", trafficMax-200, 50)
	h.setNode(t, 1, "normal@example.com", 100, 200)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "5", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable whale scope: %v", err)
	}
	// Whale moves +100/+0 on node 1 -> remaining headroom is 150, raw extra is +400/+0 -> capped to +150/+0.
	h.setNode(t, 1, "whale@example.com", trafficMax-100, 50)
	h.setTotal(t, 1, trafficMax-100, 50)
	h.setNode(t, 1, "normal@example.com", 110, 220)
	h.setTotal(t, 2, 110, 220)

	if res, err := h.runner.Tick(ctx); err != nil || res.Applied != 2 {
		t.Fatalf("cap tick = %#v, err=%v", res, err)
	}
	var up1, down1 int64
	if err := h.db.QueryRow(`SELECT up, down FROM client_traffics WHERE id = 1`).Scan(&up1, &down1); err != nil {
		t.Fatalf("read whale: %v", err)
	}
	if up1+down1 != trafficMax {
		t.Fatalf("whale up+down = %d, want capped at %d", up1+down1, trafficMax)
	}
	h.assertTotal(t, 2, 150, 300)
}

func TestScenarioExplainMatchesTickForMultiNodeClient(t *testing.T) {
	ctx := context.Background()
	h := newScenarioHarness(t, true)
	h.addNode(t, 1, "de-1")
	h.addNode(t, 2, "fr-2")
	h.addInbound(t, 1, nil)
	h.addInbound(t, 10, i64ptr(1))
	h.addInbound(t, 20, i64ptr(2))
	h.addClient(t, 1, "ali@example.com", 0, 0, 0, "", 1, 10, 20)
	h.setNode(t, 1, "ali@example.com", 0, 0)
	h.setNode(t, 2, "ali@example.com", 0, 0)

	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "2", InboundID: i64ptr(10)}); err != nil {
		t.Fatalf("enable node 1: %v", err)
	}
	if _, err := h.engine.EnableAll(ctx, engine.EnableAllRequest{Factor: "3", InboundID: i64ptr(20)}); err != nil {
		t.Fatalf("enable node 2: %v", err)
	}

	for _, tc := range []struct {
		ib       int64
		wantNode int64
		wantPPM  int64
	}{
		{1, 0, 0},
		{10, 1, 2_000_000},
		{20, 2, 3_000_000},
	} {
		exp, err := h.engine.Explain(ctx, engine.ExplainRequest{Email: "ali@example.com", InboundID: i64ptr(tc.ib), MultiInboundPolicy: policy.MultiInboundSkip})
		if err != nil {
			t.Fatalf("explain ib %d: %v", tc.ib, err)
		}
		if exp.Decision.FactorPPM != tc.wantPPM {
			t.Fatalf("explain ib %d factor = %d, want %d", tc.ib, exp.Decision.FactorPPM, tc.wantPPM)
		}
		if tc.wantNode == 0 && exp.HostNodeID != nil {
			t.Fatalf("explain ib %d node = %d, want nil", tc.ib, *exp.HostNodeID)
		}
		if tc.wantNode > 0 && (exp.HostNodeID == nil || *exp.HostNodeID != tc.wantNode) {
			t.Fatalf("explain ib %d node = %v, want %d", tc.ib, exp.HostNodeID, tc.wantNode)
		}
		if tc.wantPPM > 0 && !strings.Contains(engine.ExplainResultText(exp), "on node ") {
			t.Fatalf("explain text missing node label: %q", engine.ExplainResultText(exp))
		}
	}
}
