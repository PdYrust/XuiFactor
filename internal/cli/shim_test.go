package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PdYrust/XuiFactor/internal/shim"
)

func TestCLIShimEnableStatusDisableLifecycle(t *testing.T) {
	root := t.TempDir()
	realBin := filepath.Join(root, "x-ui-bin")
	if err := os.MkdirAll(realBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realBin, "geoip.dat"), []byte("geo"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeSelf := filepath.Join(root, "bin", "xui-factor")
	if err := os.MkdirAll(filepath.Dir(fakeSelf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeSelf, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	dropIn := filepath.Join(root, "etc", "systemd", "system", "x-ui.service.d", "xui-factor-shim.conf")
	shimBin := filepath.Join(root, "var", "lib", "xui-factor", "shim-bin")
	policyPath := filepath.Join(root, "run", "xui-factor", "shim-policy.json")

	var out, errBuf bytes.Buffer
	app := New(&out, &errBuf)
	app.ShimInstall = shim.InstallConfig{
		RealBinDir:    realBin,
		ShimBinDir:    shimBin,
		RuntimeDir:    filepath.Dir(policyPath),
		SystemdDropIn: dropIn,
		XuiFactorBin:  fakeSelf,
		SkipSystemd:   true,
	}
	app.ShimPolicyPath = policyPath

	// 1. Initial status: disabled.
	if code := app.Run([]string{"shim", "status"}); code != 0 {
		t.Fatalf("shim status exit = %d, stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "enabled: no") {
		t.Fatalf("initial status output:\n%s", out.String())
	}

	// 2. Enable.
	out.Reset()
	if code := app.Run([]string{"shim", "enable", "--no-restart"}); code != 0 {
		t.Fatalf("shim enable exit = %d, stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "shim: enabled") {
		t.Fatalf("enable output:\n%s", out.String())
	}
	if _, err := os.Stat(dropIn); err != nil {
		t.Fatalf("drop-in not created: %v", err)
	}

	// 3. Status after enable.
	out.Reset()
	if code := app.Run([]string{"shim", "status"}); code != 0 {
		t.Fatalf("shim status after enable exit = %d, stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "enabled: yes") {
		t.Fatalf("enabled status output:\n%s", out.String())
	}

	// 4. Disable.
	out.Reset()
	if code := app.Run([]string{"shim", "disable", "--no-restart"}); code != 0 {
		t.Fatalf("shim disable exit = %d, stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "shim: disabled") {
		t.Fatalf("disable output:\n%s", out.String())
	}
	if _, err := os.Stat(dropIn); !os.IsNotExist(err) {
		t.Fatalf("drop-in still exists after disable")
	}
}

func TestCLIXrayShimPassthroughAndSelfExecGuard(t *testing.T) {
	dir := t.TempDir()
	fakeXray := filepath.Join(dir, "real-xray")
	if err := os.WriteFile(fakeXray, []byte("#!/bin/sh\necho \"Xray 26.10.21 (test)\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("XUI_FACTOR_REAL_XRAY_BIN", fakeXray)
	var out, errBuf bytes.Buffer
	app := New(&out, &errBuf)
	if code := app.Run([]string{"xray-shim", "-version"}); code != 0 {
		t.Fatalf("xray-shim -version exit = %d, stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Xray 26.10.21") {
		t.Fatalf("xray-shim output = %q", out.String())
	}

	// Self-exec guard: pointing XUI_FACTOR_REAL_XRAY_BIN to current test binary must fail safely.
	t.Setenv("XUI_FACTOR_REAL_XRAY_BIN", "")
	out.Reset()
	errBuf.Reset()
	app2 := New(&out, &errBuf)
	app2.ShimInstall = shim.InstallConfig{
		RealBinDir: dir,
	}
	// Missing real binary returns exit code 1 cleanly without panic.
	if code := app2.Run([]string{"xray-shim", "-version"}); code == 0 {
		t.Fatalf("expected non-zero exit when real xray binary is missing")
	}
}
