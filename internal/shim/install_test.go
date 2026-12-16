package shim

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallEnableDisableLifecycleAndSafety(t *testing.T) {
	root := t.TempDir()
	realBinDir := filepath.Join(root, "x-ui-bin")
	if err := os.MkdirAll(realBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed geo files in real 3x-ui bin dir.
	for _, asset := range []string{"geoip.dat", "geosite.dat"} {
		if err := os.WriteFile(filepath.Join(realBinDir, asset), []byte("geo"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fakeBin := filepath.Join(root, "bin", "xui-factor")
	if err := os.MkdirAll(filepath.Dir(fakeBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := NewInstaller(InstallConfig{
		RealBinDir:    realBinDir,
		ShimBinDir:    filepath.Join(root, "shim-bin"),
		RuntimeDir:    filepath.Join(root, "run"),
		SystemdDropIn: filepath.Join(root, "etc", "systemd", "system", "x-ui.service.d", "xui-factor-shim.conf"),
		XuiFactorBin:  fakeBin,
		SkipSystemd:   true,
	})

	// Initially disabled.
	st, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status (initial): %v", err)
	}
	if st.Enabled || st.DropInPresent {
		t.Fatalf("initial status = %+v, want disabled", st)
	}

	// Enable creates shim-bin, symlinks geo assets, and writes systemd drop-in.
	res, err := mgr.Enable()
	if err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if !res.Enabled || !res.DropInWritten || !res.NeedsRestart {
		t.Fatalf("Enable result = %+v", res)
	}
	dropInBytes, err := os.ReadFile(mgr.cfg.SystemdDropIn)
	if err != nil {
		t.Fatalf("read drop-in: %v", err)
	}
	if !strings.Contains(string(dropInBytes), DropInMarker) {
		t.Fatalf("drop-in missing ownership marker:\n%s", string(dropInBytes))
	}
	if !strings.Contains(string(dropInBytes), `Environment="XUI_BIN_FOLDER=`+mgr.cfg.ShimBinDir+`"`) {
		t.Fatalf("drop-in missing XUI_BIN_FOLDER:\n%s", string(dropInBytes))
	}
	for _, asset := range []string{"geoip.dat", "geosite.dat"} {
		target, err := os.Readlink(filepath.Join(mgr.cfg.ShimBinDir, asset))
		if err != nil || target != filepath.Join(realBinDir, asset) {
			t.Fatalf("asset symlink %s -> %q (err=%v), want %q", asset, target, err, filepath.Join(realBinDir, asset))
		}
	}

	// Enable is idempotent.
	res2, err := mgr.Enable()
	if err != nil {
		t.Fatalf("second Enable: %v", err)
	}
	if res2.NeedsRestart {
		t.Fatalf("idempotent Enable should not require restart when drop-in is unchanged")
	}

	// Status reports enabled.
	st, err = mgr.Status()
	if err != nil {
		t.Fatalf("Status (enabled): %v", err)
	}
	if !st.Enabled || !st.DropInPresent || !st.ShimBinPresent {
		t.Fatalf("enabled status = %+v", st)
	}

	// Real 3x-ui writes config.json inside XUI_BIN_FOLDER; Disable must remove it cleanly,
	// while still refusing unexpected non-symlink user files.
	panelCfg := filepath.Join(mgr.cfg.ShimBinDir, "config.json")
	if err := os.WriteFile(panelCfg, []byte(`{"api":{"tag":"api"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Disable removes drop-in and shim-bin cleanly without touching realBinDir!
	disRes, err := mgr.Disable()
	if err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if disRes.Enabled || !disRes.NeedsRestart {
		t.Fatalf("Disable result = %+v", disRes)
	}
	if _, err := os.Stat(mgr.cfg.SystemdDropIn); !os.IsNotExist(err) {
		t.Fatalf("drop-in still exists after Disable")
	}
	if _, err := os.Stat(mgr.cfg.ShimBinDir); !os.IsNotExist(err) {
		t.Fatalf("shim-bin still exists after Disable")
	}
	// Real Xray assets untouched!
	if _, err := os.Stat(filepath.Join(realBinDir, "geoip.dat")); err != nil {
		t.Fatalf("real geoip.dat was touched: %v", err)
	}

	// Security hardening: Disable refuses to delete an unexpected non-symlink user file!
	if err := os.MkdirAll(mgr.cfg.ShimBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mgr.cfg.ShimBinDir, "custom-user-file.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Disable(); err == nil {
		t.Fatalf("expected Disable to refuse deleting unexpected non-symlink file")
	}
	_ = os.RemoveAll(mgr.cfg.ShimBinDir)

	// Security hardening: Disable refuses to delete a foreign drop-in without our ownership marker!
	if err := os.MkdirAll(filepath.Dir(mgr.cfg.SystemdDropIn), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mgr.cfg.SystemdDropIn, []byte("[Service]\nEnvironment=FOO=bar\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Disable(); err == nil {
		t.Fatalf("expected Disable to refuse removing foreign drop-in without ownership marker")
	}
}

func TestSyncPolicySnapshotFromStoreAndAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	ps := NewPolicyStore(filepath.Join(dir, "shim-policy.json"))
	snap := PolicySnapshot{
		Generation: 7,
		PanelRole:  "standalone",
		Inbounds: map[string]InboundPolicy{
			"inbound-1": {InboundID: 1, Tag: "inbound-1", HasScope: true, RuleID: 1, FactorPPM: 2_000_000},
		},
	}
	if err := ps.Write(snap); err != nil {
		t.Fatalf("Write: %v", err)
	}
	loaded, err := ps.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Generation != 7 || loaded.Inbounds["inbound-1"].FactorPPM != 2_000_000 {
		t.Fatalf("loaded = %+v, want generation 7 factor 2x", loaded)
	}
	// Verify written file is strict 0600 and valid JSON.
	info, err := os.Stat(ps.Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("policy file mode = %o, want 600", info.Mode().Perm())
	}
	raw, _ := os.ReadFile(ps.Path)
	var check map[string]any
	if err := json.Unmarshal(raw, &check); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
}
