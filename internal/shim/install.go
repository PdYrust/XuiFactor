package shim

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const DropInMarker = "managed by XuiFactor (xui-factor shim)"

const (
	DefaultRealBinDir    = "/usr/local/x-ui/bin"
	DefaultShimBinDir    = "/var/lib/xui-factor/shim-bin"
	DefaultRuntimeDir    = "/run/xui-factor"
	DefaultSystemdDropIn = "/etc/systemd/system/x-ui.service.d/xui-factor-shim.conf"
)

type InstallConfig struct {
	RealBinDir    string
	ShimBinDir    string
	RuntimeDir    string
	SystemdDropIn string
	XuiFactorBin  string
	PanelService  string
	SkipSystemd   bool
}

type InstallStatus struct {
	Enabled        bool
	DropInPresent  bool
	ShimBinPresent bool
	RealBinDir     string
	ShimBinDir     string
	DropInPath     string
}

type InstallResult struct {
	Enabled       bool
	DropInWritten bool
	NeedsRestart  bool
	DropInPath    string
	ShimBinDir    string
}

type Installer struct {
	cfg InstallConfig
}

func DefaultInstallConfig() InstallConfig {
	exe, err := os.Executable()
	if err != nil {
		exe = "/usr/local/bin/xui-factor"
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return InstallConfig{
		RealBinDir:    DefaultRealBinDir,
		ShimBinDir:    DefaultShimBinDir,
		RuntimeDir:    DefaultRuntimeDir,
		SystemdDropIn: DefaultSystemdDropIn,
		XuiFactorBin:  exe,
		PanelService:  "x-ui.service",
	}
}

func NewInstaller(cfg InstallConfig) *Installer {
	def := DefaultInstallConfig()
	if strings.TrimSpace(cfg.RealBinDir) == "" {
		cfg.RealBinDir = def.RealBinDir
	}
	if strings.TrimSpace(cfg.ShimBinDir) == "" {
		cfg.ShimBinDir = def.ShimBinDir
	}
	if strings.TrimSpace(cfg.RuntimeDir) == "" {
		cfg.RuntimeDir = def.RuntimeDir
	}
	if strings.TrimSpace(cfg.SystemdDropIn) == "" {
		cfg.SystemdDropIn = def.SystemdDropIn
	}
	if strings.TrimSpace(cfg.XuiFactorBin) == "" {
		cfg.XuiFactorBin = def.XuiFactorBin
	}
	if strings.TrimSpace(cfg.PanelService) == "" {
		cfg.PanelService = def.PanelService
	}
	return &Installer{cfg: cfg}
}

func (in *Installer) Status() (InstallStatus, error) {
	st := InstallStatus{
		RealBinDir: in.cfg.RealBinDir,
		ShimBinDir: in.cfg.ShimBinDir,
		DropInPath: in.cfg.SystemdDropIn,
	}

	if data, err := os.ReadFile(in.cfg.SystemdDropIn); err == nil {
		if strings.Contains(string(data), DropInMarker) {
			st.DropInPresent = true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return InstallStatus{}, err
	}

	if info, err := os.Stat(in.cfg.ShimBinDir); err == nil && info.IsDir() {
		st.ShimBinPresent = true
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return InstallStatus{}, err
	}

	st.Enabled = st.DropInPresent && st.ShimBinPresent
	return st, nil
}

func (in *Installer) Enable() (InstallResult, error) {
	realDir := filepath.Clean(in.cfg.RealBinDir)
	shimDir := filepath.Clean(in.cfg.ShimBinDir)
	if realDir == shimDir {
		return InstallResult{}, fmt.Errorf("real bin dir and shim bin dir must differ: %q", realDir)
	}
	if err := validateSafeManagedPath(shimDir, "shim-bin"); err != nil {
		return InstallResult{}, err
	}

	// Refuse to overwrite an existing user-managed drop-in.
	desiredDropIn := fmt.Sprintf("[Service]\n# %s\nEnvironment=\"XUI_BIN_FOLDER=%s\"\nEnvironment=\"XUI_FACTOR_REAL_XRAY_BIN=%s\"\n",
		DropInMarker, shimDir, filepath.Join(realDir, xrayBinaryName()))
	dropInChanged := true
	if existing, err := os.ReadFile(in.cfg.SystemdDropIn); err == nil {
		if !strings.Contains(string(existing), DropInMarker) {
			return InstallResult{}, fmt.Errorf("refusing to overwrite foreign systemd drop-in %q", in.cfg.SystemdDropIn)
		}
		if string(existing) == desiredDropIn {
			dropInChanged = false
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return InstallResult{}, err
	}

	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		return InstallResult{}, fmt.Errorf("create shim bin dir: %w", err)
	}

	// Symlink xray launcher name(s) to xui-factor.
	launcherDst := filepath.Join(shimDir, xrayBinaryName())
	if err := replaceSymlink(in.cfg.XuiFactorBin, launcherDst); err != nil {
		return InstallResult{}, fmt.Errorf("link xray shim launcher: %w", err)
	}

	// Mirror geo asset files (*.dat) from realBinDir into shimDir via symlink
	// so real Xray locates geoip.dat/geosite.dat via XRAY_LOCATION_ASSET.
	if entries, err := os.ReadDir(realDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".dat") {
				continue
			}
			src := filepath.Join(realDir, entry.Name())
			dst := filepath.Join(shimDir, entry.Name())
			if err := replaceSymlink(src, dst); err != nil {
				return InstallResult{}, fmt.Errorf("link asset %s: %w", entry.Name(), err)
			}
		}
	}

	if dropInChanged {
		if err := os.MkdirAll(filepath.Dir(in.cfg.SystemdDropIn), 0o755); err != nil {
			return InstallResult{}, fmt.Errorf("create systemd drop-in dir: %w", err)
		}
		if err := writeFileAtomicMode(in.cfg.SystemdDropIn, []byte(desiredDropIn), 0o644); err != nil {
			return InstallResult{}, fmt.Errorf("write systemd drop-in: %w", err)
		}
		if err := in.reloadAndRestartPanel(); err != nil {
			return InstallResult{}, err
		}
	}

	return InstallResult{
		Enabled:       true,
		DropInWritten: dropInChanged,
		NeedsRestart:  dropInChanged && in.cfg.SkipSystemd,
		DropInPath:    in.cfg.SystemdDropIn,
		ShimBinDir:    shimDir,
	}, nil
}

func (in *Installer) Disable() (InstallResult, error) {
	shimDir := filepath.Clean(in.cfg.ShimBinDir)
	if err := validateSafeManagedPath(shimDir, "shim-bin"); err != nil {
		return InstallResult{}, err
	}

	dropInExisted := false
	if data, err := os.ReadFile(in.cfg.SystemdDropIn); err == nil {
		if !strings.Contains(string(data), DropInMarker) {
			return InstallResult{}, fmt.Errorf("refusing to remove foreign systemd drop-in %q", in.cfg.SystemdDropIn)
		}
		dropInExisted = true
		if err := os.Remove(in.cfg.SystemdDropIn); err != nil {
			return InstallResult{}, fmt.Errorf("remove systemd drop-in: %w", err)
		}
		// Remove drop-in directory only if empty.
		_ = os.Remove(filepath.Dir(in.cfg.SystemdDropIn))
	} else if !errors.Is(err, os.ErrNotExist) {
		return InstallResult{}, err
	}

	if entries, err := os.ReadDir(shimDir); err == nil {
		for _, entry := range entries {
			p := filepath.Join(shimDir, entry.Name())
			info, err := os.Lstat(p)
			if err != nil {
				continue
			}
			// 3x-ui writes its own config.json and temp files inside XUI_BIN_FOLDER;
			// remove those known panel-generated files alongside our symlinks, while
			// still refusing to wipe any unexpected user files placed in shimDir.
			if info.Mode()&os.ModeSymlink == 0 && !isPanelGeneratedBinFile(entry.Name()) {
				return InstallResult{}, fmt.Errorf("refusing to delete non-symlink file %q inside shim dir", p)
			}
			if err := os.Remove(p); err != nil {
				return InstallResult{}, fmt.Errorf("remove shim entry %q: %w", p, err)
			}
		}
		if err := os.Remove(shimDir); err != nil {
			return InstallResult{}, fmt.Errorf("remove shim dir: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return InstallResult{}, err
	}

	if dropInExisted {
		if err := in.reloadAndRestartPanel(); err != nil {
			return InstallResult{}, err
		}
	}

	return InstallResult{
		Enabled:      false,
		NeedsRestart: dropInExisted && in.cfg.SkipSystemd,
		DropInPath:   in.cfg.SystemdDropIn,
		ShimBinDir:   shimDir,
	}, nil
}

func (in *Installer) reloadAndRestartPanel() error {
	if in.cfg.SkipSystemd {
		return nil
	}
	if out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("systemctl", "try-restart", in.cfg.PanelService).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl try-restart %s: %w (%s)", in.cfg.PanelService, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func xrayBinaryName() string {
	arch := runtime.GOARCH
	if arch == "arm" {
		arch = "arm32"
	}
	return fmt.Sprintf("xray-%s-%s", runtime.GOOS, arch)
}

func isPanelGeneratedBinFile(name string) bool {
	return name == "config.json" || strings.HasPrefix(name, ".config-") && strings.HasSuffix(name, ".tmp")
}

func validateSafeManagedPath(path, requiredBase string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("managed path must be absolute: %q", path)
	}
	if filepath.Base(path) != requiredBase {
		return fmt.Errorf("managed path %q must end with %q", path, requiredBase)
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("managed path %q must not be a symlink", path)
	}
	return nil
}

func replaceSymlink(target, linkPath string) error {
	if info, err := os.Lstat(linkPath); err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("refusing to replace non-symlink path %q", linkPath)
		}
		if err := os.Remove(linkPath); err != nil {
			return err
		}
	}
	return os.Symlink(target, linkPath)
}

func writeFileAtomicMode(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".shim-dropin-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
