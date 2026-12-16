package shim

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type WrapperConfig struct {
	RealBinary    string
	Args          []string
	BackendListen string
	RuntimeDir    string
	PolicyPath    string
	PolicyStore   *PolicyStore
	Snapshot      PolicySnapshot
	Stdout        io.Writer
	Stderr        io.Writer
	OnChildStart  func(pid int)
}

// IsServerInvocation reports whether args ask Xray to run its proxy server
// (as opposed to utility commands like -version, x25519, tls, or -test).
func IsServerInvocation(args []string) bool {
	if len(args) == 0 {
		return false
	}
	hasConfigFlag := false
	for _, arg := range args {
		switch arg {
		case "-test", "--test", "-version", "--version", "-h", "--help":
			return false
		case "-c", "--config", "-config":
			hasConfigFlag = true
		default:
			if strings.HasPrefix(arg, "-c=") || strings.HasPrefix(arg, "--config=") || strings.HasPrefix(arg, "-config=") {
				hasConfigFlag = true
			}
		}
	}
	if args[0] == "run" {
		return hasConfigFlag
	}
	return hasConfigFlag
}

// IsConfigTestInvocation reports whether args invoke "run -test -c <file>".
func IsConfigTestInvocation(args []string) bool {
	if len(args) == 0 || args[0] != "run" {
		return false
	}
	hasTest := false
	hasCfg := false
	for _, arg := range args[1:] {
		if arg == "-test" || arg == "--test" {
			hasTest = true
		}
		if arg == "-c" || arg == "--config" || arg == "-config" || strings.HasPrefix(arg, "-c=") || strings.HasPrefix(arg, "--config=") {
			hasCfg = true
		}
	}
	return hasTest && hasCfg
}

func extractConfigPath(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if (arg == "-c" || arg == "--config" || arg == "-config") && i+1 < len(args) {
			return args[i+1], true
		}
		if strings.HasPrefix(arg, "-c=") {
			return strings.TrimPrefix(arg, "-c="), true
		}
		if strings.HasPrefix(arg, "--config=") {
			return strings.TrimPrefix(arg, "--config="), true
		}
		if strings.HasPrefix(arg, "-config=") {
			return strings.TrimPrefix(arg, "-config="), true
		}
	}
	return "", false
}

func replaceConfigPath(args []string, newPath string) []string {
	out := make([]string, len(args))
	copy(out, args)
	for i := 0; i < len(out); i++ {
		arg := out[i]
		if (arg == "-c" || arg == "--config" || arg == "-config") && i+1 < len(out) {
			out[i+1] = newPath
			return out
		}
		if strings.HasPrefix(arg, "-c=") {
			out[i] = "-c=" + newPath
			return out
		}
		if strings.HasPrefix(arg, "--config=") {
			out[i] = "--config=" + newPath
			return out
		}
		if strings.HasPrefix(arg, "-config=") {
			out[i] = "-config=" + newPath
			return out
		}
	}
	return out
}

func RunWrapper(ctx context.Context, cfg WrapperConfig) error {
	if strings.TrimSpace(cfg.RealBinary) == "" {
		return errors.New("real xray binary path is required")
	}
	if cfg.Stdout == nil {
		cfg.Stdout = os.Stdout
	}
	if cfg.Stderr == nil {
		cfg.Stderr = os.Stderr
	}

	if IsConfigTestInvocation(cfg.Args) {
		return runConfigTest(ctx, cfg)
	}
	if !IsServerInvocation(cfg.Args) {
		return runPassthrough(ctx, cfg)
	}

	cfgPath, ok := extractConfigPath(cfg.Args)
	if !ok || cfgPath == "" {
		return runPassthrough(ctx, cfg)
	}

	rawConfig, err := os.ReadFile(cfgPath)
	if err != nil {
		return fmt.Errorf("read xray config %q: %w", cfgPath, err)
	}

	runtimeDir := cfg.RuntimeDir
	if runtimeDir == "" {
		runtimeDir = DefaultRuntimeDir
	}
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return fmt.Errorf("create shim runtime dir: %w", err)
	}

	backendListen := cfg.BackendListen
	if backendListen == "" {
		ln, err := reserveFreeLoopbackPort()
		if err != nil {
			return fmt.Errorf("reserve private xray api port: %w", err)
		}
		backendListen = ln
	}

	var pStore *PolicyStore
	snap := cfg.Snapshot
	if cfg.PolicyStore != nil {
		pStore = cfg.PolicyStore
	} else if cfg.PolicyPath != "" {
		pStore = NewPolicyStore(cfg.PolicyPath)
	}
	if pStore != nil && snap.Generation == 0 {
		if loaded, err := pStore.Load(); err == nil && loaded.Generation > 0 {
			snap = loaded
		}
	}

	rewritten, err := RewriteConfig(rawConfig, snap, backendListen)
	if err != nil {
		if errors.Is(err, ErrNoAPISection) {
			return runPassthrough(ctx, cfg)
		}
		return fmt.Errorf("rewrite xray config: %w", err)
	}

	tmpFile, err := os.CreateTemp(runtimeDir, ".xray-config-*.json")
	if err != nil {
		return fmt.Errorf("create private xray config: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = os.Remove(tmpPath)
	}()
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if _, err := tmpFile.Write(rewritten.JSON); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}

	runCtx, stopSignals := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()

	// Start frontend listener BEFORE launching real Xray so 3x-ui never sees
	// ECONNREFUSED on 127.0.0.1:<apiPort> while Xray initializes!
	proxy, err := StartProxy(runCtx, ProxyConfig{
		FrontendListen: rewritten.FrontendListen,
		BackendNetwork: rewritten.BackendNetwork,
		BackendAddress: rewritten.BackendAddress,
		Snapshot:       snap,
	})
	if err != nil {
		return err
	}
	defer func() { _ = proxy.Close() }()

	childArgs := replaceConfigPath(cfg.Args, tmpPath)
	child := exec.Command(cfg.RealBinary, childArgs...)
	child.Stdout = cfg.Stdout
	child.Stderr = cfg.Stderr
	if err := child.Start(); err != nil {
		return fmt.Errorf("start real xray %q: %w", cfg.RealBinary, err)
	}
	if cfg.OnChildStart != nil {
		cfg.OnChildStart(child.Process.Pid)
	}

	childDone := make(chan error, 1)
	go func() {
		childDone <- child.Wait()
	}()

	if pStore != nil {
		go WatchPolicy(runCtx, pStore, 250*time.Millisecond, func(next PolicySnapshot) {
			proxy.Reload(next, nil)
			// Brief settle window so Xray opens its private backend gRPC port
			// when policy changed right at boot, then live-relabel existing users.
			reconcileCtx, cancel := context.WithTimeout(runCtx, 5*time.Second)
			defer cancel()
			_ = proxy.ReconcileBackendUsers(reconcileCtx)
		})
	}
	// Also reconcile once right after Xray boots in case policy updated while
	// Xray was starting up before WatchPolicy saw a second change.
	go func() {
		reconcileCtx, cancel := context.WithTimeout(runCtx, 5*time.Second)
		defer cancel()
		_ = proxy.ReconcileBackendUsers(reconcileCtx)
	}()

	select {
	case childErr := <-childDone:
		return childErr
	case <-runCtx.Done():
		_ = child.Process.Signal(syscall.SIGTERM)
		select {
		case <-childDone:
		case <-time.After(5 * time.Second):
			_ = child.Process.Kill()
			<-childDone
		}
		return nil
	}
}

func reserveFreeLoopbackPort() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr, nil
}

func runConfigTest(ctx context.Context, cfg WrapperConfig) error {
	cfgPath, ok := extractConfigPath(cfg.Args)
	if !ok || cfgPath == "" {
		return runPassthrough(ctx, cfg)
	}
	rawConfig, err := os.ReadFile(cfgPath)
	if err != nil {
		return runPassthrough(ctx, cfg)
	}
	runtimeDir := cfg.RuntimeDir
	if runtimeDir == "" {
		runtimeDir = os.TempDir()
	}
	_ = os.MkdirAll(runtimeDir, 0o755)
	backendSock := filepath.Join(runtimeDir, fmt.Sprintf("xray-test-%d.sock", os.Getpid()))
	defer func() { _ = os.Remove(backendSock) }()

	var pStore *PolicyStore
	snap := cfg.Snapshot
	if cfg.PolicyStore != nil {
		pStore = cfg.PolicyStore
	} else if cfg.PolicyPath != "" {
		pStore = NewPolicyStore(cfg.PolicyPath)
	}
	if pStore != nil && snap.Generation == 0 {
		if loaded, err := pStore.Load(); err == nil && loaded.Generation > 0 {
			snap = loaded
		}
	}

	rewritten, err := RewriteConfig(rawConfig, snap, backendSock)
	if err != nil {
		// Fall back to testing the original config if rewriting fails so valid
		// panel configs are never falsely rejected.
		return runPassthrough(ctx, cfg)
	}
	tmpFile, err := os.CreateTemp(runtimeDir, ".xray-test-*.json")
	if err != nil {
		return runPassthrough(ctx, cfg)
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	_ = tmpFile.Chmod(0o600)
	_, _ = tmpFile.Write(rewritten.JSON)
	_ = tmpFile.Close()

	cmd := exec.CommandContext(ctx, cfg.RealBinary, replaceConfigPath(cfg.Args, tmpPath)...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err = cmd.Run()
	if err != nil {
		// If the real Xray version does not support unix api.listen, fall back to validating original config.
		if fbErr := runPassthrough(ctx, cfg); fbErr == nil {
			return nil
		}
		_, _ = cfg.Stderr.Write(buf.Bytes())
		return err
	}
	_, _ = cfg.Stdout.Write(buf.Bytes())
	return nil
}

func runPassthrough(ctx context.Context, cfg WrapperConfig) error {
	cmd := exec.CommandContext(ctx, cfg.RealBinary, cfg.Args...)
	cmd.Stdout = cfg.Stdout
	cmd.Stderr = cfg.Stderr
	return cmd.Run()
}
