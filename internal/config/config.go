package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	DefaultPath                  = "/etc/xui-factor/config.json"
	DefaultDatabasePath          = "/etc/x-ui/x-ui.db"
	DefaultBackupDir             = "/var/backups/xui-factor"
	DefaultLogLevel              = "info"
	DefaultMissingClientGrace    = 30 * time.Second
	DefaultDisabledRuleRetention = 7 * 24 * time.Hour
	DefaultAuditRetention        = 30 * 24 * time.Hour
	DefaultShimPolicyPath        = "/run/xui-factor/shim-policy.json"

	BackendAuto     = "auto"
	BackendSQLite   = "sqlite"
	BackendPostgres = "postgres"

	MultiInboundSkip = "skip"
	MultiInboundMin  = "min"
	MultiInboundMax  = "max"
)

type Config struct {
	DatabasePath          string
	DatabaseBackend       string
	DatabaseDSN           string
	PollInterval          time.Duration
	BusyTimeout           time.Duration
	BackupDir             string
	EnableBackups         bool
	LogLevel              string
	AutoCleanup           bool
	MissingClientGrace    time.Duration
	DisabledRuleRetention time.Duration
	AuditRetention        time.Duration
	FactorOnManagedNode   bool
	MultiInboundPolicy    string
	ShimEnabled           bool
	ShimPolicyPath        string
}

type fileConfig struct {
	DatabasePath          string `json:"database_path"`
	DatabaseBackend       string `json:"database_backend"`
	DatabaseDSN           string `json:"database_dsn"`
	PollInterval          string `json:"poll_interval"`
	BusyTimeout           string `json:"busy_timeout"`
	BackupDir             string `json:"backup_dir"`
	EnableBackups         *bool  `json:"enable_backups"`
	LogLevel              string `json:"log_level"`
	AutoCleanup           *bool  `json:"auto_cleanup"`
	MissingClientGrace    string `json:"missing_client_grace"`
	DisabledRuleRetention string `json:"disabled_rule_retention"`
	AuditRetention        string `json:"audit_retention"`
	FactorOnManagedNode   *bool  `json:"factor_on_managed_node"`
	MultiInboundPolicy    string `json:"multi_inbound_policy"`
	ShimEnabled           *bool  `json:"shim_enabled"`
	ShimPolicyPath        string `json:"shim_policy_path"`
}

func Defaults() Config {
	return Config{
		DatabasePath:          DefaultDatabasePath,
		DatabaseBackend:       BackendAuto,
		PollInterval:          5 * time.Second,
		BusyTimeout:           5 * time.Second,
		BackupDir:             DefaultBackupDir,
		EnableBackups:         true,
		LogLevel:              DefaultLogLevel,
		AutoCleanup:           true,
		MissingClientGrace:    DefaultMissingClientGrace,
		DisabledRuleRetention: DefaultDisabledRuleRetention,
		AuditRetention:        DefaultAuditRetention,
		MultiInboundPolicy:    MultiInboundSkip,
		ShimPolicyPath:        DefaultShimPolicyPath,
	}
}

// The panel's service environment file on Debian, Arch, and RHEL layouts.
var panelEnvFilePaths = []string{
	"/etc/default/x-ui",
	"/etc/conf.d/x-ui",
	"/etc/sysconfig/x-ui",
}

// applyDatabaseEnv resolves an auto backend the way the panel does: only
// XUI_DB_TYPE selects PostgreSQL, and XUI_DB_DSN then supplies the connection.
// On SQLite, XUI_DB_FOLDER relocates x-ui.db when no explicit path was set.
// Config file values keep precedence, and the process environment wins over
// the panel environment file.
func applyDatabaseEnv(cfg *Config, explicitDatabasePath bool) {
	var panelValues map[string]string
	lookup := func(key string) string {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
		if panelValues == nil {
			panelValues = readPanelEnvValues(panelEnvFilePaths)
		}
		return panelValues[key]
	}
	backend, _ := normalizeBackend(cfg.DatabaseBackend)
	switch backend {
	case BackendPostgres:
		if strings.TrimSpace(cfg.DatabaseDSN) == "" {
			cfg.DatabaseDSN = lookup("XUI_DB_DSN")
		}
		return
	case BackendSQLite:
	default:
		if strings.TrimSpace(cfg.DatabaseDSN) != "" {
			return
		}
		if kind, _ := normalizeBackend(lookup("XUI_DB_TYPE")); kind == BackendPostgres {
			cfg.DatabaseBackend = BackendPostgres
			cfg.DatabaseDSN = lookup("XUI_DB_DSN")
			return
		}
	}
	if !explicitDatabasePath {
		if folder := lookup("XUI_DB_FOLDER"); folder != "" {
			cfg.DatabasePath = filepath.Join(folder, "x-ui.db")
		}
	}
}

func normalizeBackend(value string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", BackendAuto:
		return BackendAuto, true
	case BackendSQLite:
		return BackendSQLite, true
	case BackendPostgres, "postgresql", "pg":
		return BackendPostgres, true
	default:
		return "", false
	}
}

// readPanelEnvValues extracts XUI_DB_TYPE and XUI_DB_DSN from KEY=VALUE
// environment files. Missing files are skipped and the first value wins.
func readPanelEnvValues(paths []string) map[string]string {
	values := make(map[string]string, 2)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if rest, ok := strings.CutPrefix(line, "export"); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
				line = strings.TrimSpace(rest)
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			key = strings.TrimSpace(key)
			if key != "XUI_DB_TYPE" && key != "XUI_DB_DSN" && key != "XUI_DB_FOLDER" {
				continue
			}
			if _, exists := values[key]; exists {
				continue
			}
			value = strings.TrimSpace(value)
			if len(value) >= 2 {
				first, last := value[0], value[len(value)-1]
				if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
					value = value[1 : len(value)-1]
				}
			}
			values[key] = value
		}
	}
	return values
}

// ResolvedBackend applies an explicit backend first; on auto a DSN selects
// PostgreSQL.
func (c Config) ResolvedBackend() string {
	switch backend, _ := normalizeBackend(c.DatabaseBackend); backend {
	case BackendSQLite, BackendPostgres:
		return backend
	}
	if strings.TrimSpace(c.DatabaseDSN) != "" {
		return BackendPostgres
	}
	return BackendSQLite
}

// DatabaseLabel identifies the database for command output without the password.
func (c Config) DatabaseLabel() string {
	if c.ResolvedBackend() == BackendPostgres {
		return RedactDSN(c.DatabaseDSN)
	}
	return c.DatabasePath
}

func RedactDSN(dsn string) string {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return ""
	}
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		if _, hasPassword := u.User.Password(); hasPassword {
			u.User = url.UserPassword(u.User.Username(), "REDACTED")
		}
		query := u.Query()
		for key := range query {
			if strings.EqualFold(key, "password") || strings.EqualFold(key, "sslpassword") {
				query.Set(key, "REDACTED")
			}
		}
		u.RawQuery = query.Encode()
		return u.String()
	}
	passwordField := regexp.MustCompile(`(?i)(password\s*=\s*)('[^']*'|"[^"]*"|\S+)`)
	return passwordField.ReplaceAllString(dsn, "${1}REDACTED")
}

func Load(path string) (Config, error) {
	cfg := Defaults()
	if path == "" {
		path = DefaultPath
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			applyDatabaseEnv(&cfg, false)
			if err := cfg.Validate(); err != nil {
				return Config{}, err
			}
			return cfg, nil
		}
		return Config{}, fmt.Errorf("read config: %w", err)
	}

	var raw fileConfig
	if err := json.Unmarshal(data, &raw); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}

	explicitDatabasePath := strings.TrimSpace(raw.DatabasePath) != ""
	if explicitDatabasePath {
		cfg.DatabasePath = strings.TrimSpace(raw.DatabasePath)
	}
	if value := strings.TrimSpace(raw.DatabaseBackend); value != "" {
		backend, ok := normalizeBackend(value)
		if !ok {
			return Config{}, fmt.Errorf("invalid database_backend %q: use auto, sqlite, or postgres", value)
		}
		cfg.DatabaseBackend = backend
	}
	if strings.TrimSpace(raw.DatabaseDSN) != "" {
		cfg.DatabaseDSN = strings.TrimSpace(raw.DatabaseDSN)
	}
	applyDatabaseEnv(&cfg, explicitDatabasePath)
	if strings.TrimSpace(raw.PollInterval) != "" {
		d, err := parseDuration(strings.TrimSpace(raw.PollInterval))
		if err != nil {
			return Config{}, fmt.Errorf("invalid poll_interval: %w", err)
		}
		cfg.PollInterval = d
	}
	if strings.TrimSpace(raw.BusyTimeout) != "" {
		d, err := parseDuration(strings.TrimSpace(raw.BusyTimeout))
		if err != nil {
			return Config{}, fmt.Errorf("invalid busy_timeout: %w", err)
		}
		cfg.BusyTimeout = d
	}
	if strings.TrimSpace(raw.BackupDir) != "" {
		cfg.BackupDir = strings.TrimSpace(raw.BackupDir)
	}
	if raw.EnableBackups != nil {
		cfg.EnableBackups = *raw.EnableBackups
	}
	if strings.TrimSpace(raw.LogLevel) != "" {
		cfg.LogLevel = strings.TrimSpace(raw.LogLevel)
	}
	if raw.AutoCleanup != nil {
		cfg.AutoCleanup = *raw.AutoCleanup
	}
	if raw.FactorOnManagedNode != nil {
		cfg.FactorOnManagedNode = *raw.FactorOnManagedNode
	}
	if raw.ShimEnabled != nil {
		cfg.ShimEnabled = *raw.ShimEnabled
	}
	if strings.TrimSpace(raw.ShimPolicyPath) != "" {
		cfg.ShimPolicyPath = strings.TrimSpace(raw.ShimPolicyPath)
	}
	if strings.TrimSpace(raw.MultiInboundPolicy) != "" {
		normalized, ok := normalizeMultiInboundPolicy(raw.MultiInboundPolicy)
		if !ok {
			return Config{}, fmt.Errorf("invalid multi_inbound_policy %q: use skip, min, or max", raw.MultiInboundPolicy)
		}
		cfg.MultiInboundPolicy = normalized
	}
	if strings.TrimSpace(raw.MissingClientGrace) != "" {
		d, err := parseDuration(strings.TrimSpace(raw.MissingClientGrace))
		if err != nil {
			return Config{}, fmt.Errorf("invalid missing_client_grace: %w", err)
		}
		cfg.MissingClientGrace = d
	}
	if strings.TrimSpace(raw.DisabledRuleRetention) != "" {
		d, err := parseDuration(strings.TrimSpace(raw.DisabledRuleRetention))
		if err != nil {
			return Config{}, fmt.Errorf("invalid disabled_rule_retention: %w", err)
		}
		cfg.DisabledRuleRetention = d
	}
	if strings.TrimSpace(raw.AuditRetention) != "" {
		d, err := parseDuration(strings.TrimSpace(raw.AuditRetention))
		if err != nil {
			return Config{}, fmt.Errorf("invalid audit_retention: %w", err)
		}
		cfg.AuditRetention = d
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	if _, ok := normalizeBackend(c.DatabaseBackend); !ok {
		return fmt.Errorf("invalid database_backend %q: use auto, sqlite, or postgres", c.DatabaseBackend)
	}
	switch c.ResolvedBackend() {
	case BackendPostgres:
		if strings.TrimSpace(c.DatabaseDSN) == "" {
			return errors.New("database_dsn is required for the postgres backend")
		}
	default:
		if strings.TrimSpace(c.DatabasePath) == "" {
			return errors.New("database_path is required")
		}
	}
	if c.PollInterval <= 0 {
		return errors.New("poll_interval must be positive")
	}
	if c.BusyTimeout <= 0 {
		return errors.New("busy_timeout must be positive")
	}
	if strings.TrimSpace(c.BackupDir) == "" {
		return errors.New("backup_dir is required")
	}
	if strings.TrimSpace(c.LogLevel) == "" {
		return errors.New("log_level is required")
	}
	if c.MissingClientGrace <= 0 {
		return errors.New("missing_client_grace must be positive")
	}
	if c.DisabledRuleRetention <= 0 {
		return errors.New("disabled_rule_retention must be positive")
	}
	if c.AuditRetention <= 0 {
		return errors.New("audit_retention must be positive")
	}
	if _, ok := normalizeMultiInboundPolicy(c.MultiInboundPolicy); !ok {
		return fmt.Errorf("invalid multi_inbound_policy %q: use skip, min, or max", c.MultiInboundPolicy)
	}
	return nil
}

func normalizeMultiInboundPolicy(value string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", MultiInboundSkip:
		return MultiInboundSkip, true
	case MultiInboundMin:
		return MultiInboundMin, true
	case MultiInboundMax:
		return MultiInboundMax, true
	default:
		return "", false
	}
}

func parseDuration(value string) (time.Duration, error) {
	if d, err := time.ParseDuration(value); err == nil {
		return d, nil
	}
	if !strings.HasSuffix(value, "d") {
		return 0, fmt.Errorf("time: invalid duration %q", value)
	}
	daysPart := strings.TrimSuffix(value, "d")
	if strings.TrimSpace(daysPart) == "" {
		return 0, fmt.Errorf("time: invalid duration %q", value)
	}
	days, err := time.ParseDuration(daysPart + "h")
	if err != nil {
		return 0, fmt.Errorf("time: invalid duration %q", value)
	}
	return days * 24, nil
}
