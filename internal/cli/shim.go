package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/PdYrust/XuiFactor/internal/config"
	"github.com/PdYrust/XuiFactor/internal/daemon"
	"github.com/PdYrust/XuiFactor/internal/shim"
)

func (a *App) runXrayShim(ctx context.Context, args []string) int {
	realBin, err := resolveRealXrayBinary()
	if err != nil {
		a.printError(err)
		return 1
	}

	runtimeDir := shim.DefaultRuntimeDir
	policyPath := shim.DefaultPolicyPath
	if cfg, err := config.Load(effectiveConfigPath(commonOptions{})); err == nil && cfg.ShimPolicyPath != "" {
		policyPath = cfg.ShimPolicyPath
		runtimeDir = filepath.Dir(policyPath)
	}

	runCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	err = shim.RunWrapper(runCtx, shim.WrapperConfig{
		RealBinary:  realBin,
		Args:        args,
		RuntimeDir:  runtimeDir,
		PolicyPath:  policyPath,
		PolicyStore: shim.NewPolicyStore(policyPath),
		Stdout:      a.Out,
		Stderr:      a.Err,
	})
	if err != nil {
		a.printError(err)
		return 1
	}
	return 0
}

func resolveRealXrayBinary() (string, error) {
	if envPath := strings.TrimSpace(os.Getenv("XUI_FACTOR_REAL_XRAY_BIN")); envPath != "" {
		return validateRealXrayPath(envPath)
	}
	arch := runtime.GOARCH
	if arch == "arm" {
		arch = "arm32"
	}
	name := fmt.Sprintf("xray-%s-%s", runtime.GOOS, arch)
	for _, dir := range []string{"/usr/local/x-ui/bin", "/etc/x-ui/bin"} {
		candidate := filepath.Join(dir, name)
		if _, err := os.Stat(candidate); err == nil {
			return validateRealXrayPath(candidate)
		}
	}
	return "", fmt.Errorf("real xray binary %q not found in /usr/local/x-ui/bin", name)
}

func validateRealXrayPath(candidate string) (string, error) {
	cleaned := filepath.Clean(candidate)
	info, err := os.Stat(cleaned)
	if err != nil {
		return "", fmt.Errorf("real xray binary %q: %w", cleaned, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("real xray binary %q is a directory", cleaned)
	}
	self, selfErr := os.Executable()
	if selfErr == nil {
		selfResolved, err1 := filepath.EvalSymlinks(self)
		candResolved, err2 := filepath.EvalSymlinks(cleaned)
		if err1 == nil && err2 == nil && selfResolved == candResolved {
			return "", fmt.Errorf("refusing recursive exec: real xray path %q points to xui-factor itself", cleaned)
		}
	}
	return cleaned, nil
}

func (a *App) runShim(ctx context.Context, opts commonOptions, args []string) int {
	if len(args) == 0 {
		a.printError(fmt.Errorf("shim: expected subcommand enable, disable, or status"))
		return 2
	}
	switch args[0] {
	case "enable":
		return a.runShimToggle(ctx, opts, args[1:], true)
	case "disable":
		return a.runShimToggle(ctx, opts, args[1:], false)
	case "status":
		return a.runShimStatus(ctx, opts, args[1:])
	default:
		a.printError(fmt.Errorf("shim: unknown subcommand %q", args[0]))
		return 2
	}
}

func (a *App) runShimToggle(ctx context.Context, opts commonOptions, args []string, enable bool) int {
	noRestart := false
	realBinDir := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--no-restart":
			noRestart = true
		case "--real-bin-dir":
			if i+1 >= len(args) {
				a.printError(fmt.Errorf("shim: --real-bin-dir requires a path"))
				return 2
			}
			realBinDir = args[i+1]
			i++
		default:
			a.printError(fmt.Errorf("shim: unexpected argument %q", args[i]))
			return 2
		}
	}

	installCfg := a.ShimInstall
	if realBinDir != "" {
		installCfg.RealBinDir = realBinDir
	}
	if noRestart {
		installCfg.SkipSystemd = true
	}
	mgr := shim.NewInstaller(installCfg)

	var res shim.InstallResult
	var err error
	if enable {
		res, err = mgr.Enable()
	} else {
		res, err = mgr.Disable()
	}
	if err != nil {
		a.printError(err)
		return 1
	}

	// Synchronize the policy snapshot immediately when enabling (best-effort if DB exists).
	if enable {
		if _, st, cfg, stErr := a.openService(ctx, opts); stErr == nil {
			_, _ = daemon.SyncShimPolicy(ctx, st, shim.NewPolicyStore(cfg.ShimPolicyPath), time.Now())
			_ = st.Close()
		}
	}

	out := newOutput(a.Out)
	if enable {
		out.Summary("shim", "enabled")
	} else {
		out.Summary("shim", "disabled")
	}
	out.Section("Shim")
	out.Field("enabled", yesNo(res.Enabled))
	out.Field("drop-in", res.DropInPath)
	out.Field("shim bin dir", res.ShimBinDir)
	if res.NeedsRestart {
		out.Field("next step", "restart x-ui.service to apply XUI_BIN_FOLDER")
	}
	return 0
}

func (a *App) runShimStatus(ctx context.Context, opts commonOptions, args []string) int {
	if len(args) != 0 {
		a.printError(fmt.Errorf("shim status: unexpected argument %q", args[0]))
		return 2
	}
	mgr := shim.NewInstaller(a.ShimInstall)
	st, err := mgr.Status()
	if err != nil {
		a.printError(err)
		return 1
	}
	out := newOutput(a.Out)
	out.Summary("shim", "status")
	out.Section("Shim")
	out.Field("enabled", yesNo(st.Enabled))
	out.Field("drop-in", st.DropInPath)
	out.Field("shim bin dir", st.ShimBinDir)
	out.Field("real bin dir", st.RealBinDir)

	policyPath := a.ShimPolicyPath
	if policyPath == "" {
		if cfg, err := loadConfig(opts); err == nil && cfg.ShimPolicyPath != "" {
			policyPath = cfg.ShimPolicyPath
		} else {
			policyPath = shim.DefaultPolicyPath
		}
	}
	if snap, err := shim.NewPolicyStore(policyPath).Load(); err == nil && snap.Generation > 0 {
		out.Field("policy generation", snap.Generation)
		out.Field("policy inbounds", len(snap.Inbounds))
	}
	return 0
}
