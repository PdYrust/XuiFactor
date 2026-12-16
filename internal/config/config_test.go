package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCleanupConfigDefaults(t *testing.T) {
	cfg := Defaults()
	if !cfg.AutoCleanup {
		t.Fatal("auto cleanup default = false, want true")
	}
	if cfg.MissingClientGrace != 30*time.Second {
		t.Fatalf("missing grace = %s, want 30s", cfg.MissingClientGrace)
	}
	if cfg.DisabledRuleRetention != 7*24*time.Hour {
		t.Fatalf("disabled retention = %s, want 168h", cfg.DisabledRuleRetention)
	}
	if cfg.AuditRetention != 30*24*time.Hour {
		t.Fatalf("audit retention = %s, want 720h", cfg.AuditRetention)
	}
}

func TestCleanupConfigLoadsOptionalFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	data := `{
  "auto_cleanup": false,
  "missing_client_grace": "45s",
  "disabled_rule_retention": "7d",
  "audit_retention": "30d"
}`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.AutoCleanup {
		t.Fatal("auto cleanup = true, want false")
	}
	if cfg.MissingClientGrace != 45*time.Second || cfg.DisabledRuleRetention != 7*24*time.Hour || cfg.AuditRetention != 30*24*time.Hour {
		t.Fatalf("unexpected cleanup config: %#v", cfg)
	}
}

func TestCleanupConfigValidationRejectsInvalidDuration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"missing_client_grace":"0s"}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "missing_client_grace must be positive") {
		t.Fatalf("expected missing_client_grace validation error, got %v", err)
	}
}

func TestDatabaseBackendResolution(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"default is sqlite", Defaults(), BackendSQLite},
		{"dsn implies postgres", Config{DatabaseBackend: BackendAuto, DatabaseDSN: "postgres://x"}, BackendPostgres},
		{"explicit postgres", Config{DatabaseBackend: BackendPostgres}, BackendPostgres},
		{"postgres alias", Config{DatabaseBackend: "PostgreSQL"}, BackendPostgres},
		{"explicit sqlite wins over dsn", Config{DatabaseBackend: BackendSQLite, DatabaseDSN: "postgres://x"}, BackendSQLite},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.ResolvedBackend(); got != tc.want {
				t.Fatalf("backend = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestDatabaseBackendValidation(t *testing.T) {
	cfg := Defaults()
	cfg.DatabaseBackend = BackendPostgres
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "database_dsn") {
		t.Fatalf("expected database_dsn validation error, got %v", err)
	}
	cfg.DatabaseDSN = "postgres://xui@127.0.0.1/xui"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("postgres config should validate: %v", err)
	}
}

func TestRedactDSN(t *testing.T) {
	urlForm := RedactDSN("postgres://xui:secret@127.0.0.1:5432/xui?sslmode=disable")
	if strings.Contains(urlForm, "secret") || !strings.Contains(urlForm, "xui:REDACTED@") {
		t.Fatalf("url dsn not redacted: %s", urlForm)
	}
	queryForm := RedactDSN("postgres://xui@127.0.0.1:5432/xui?password=secret&sslmode=disable")
	if strings.Contains(queryForm, "secret") || !strings.Contains(queryForm, "password=REDACTED") {
		t.Fatalf("query dsn not redacted: %s", queryForm)
	}
	keywordForm := RedactDSN("host=127.0.0.1 user=xui password=secret dbname=xui")
	if strings.Contains(keywordForm, "secret") || !strings.Contains(keywordForm, "password=REDACTED") {
		t.Fatalf("keyword dsn not redacted: %s", keywordForm)
	}
	if got := RedactDSN(""); got != "" {
		t.Fatalf("empty dsn = %q, want empty", got)
	}
}

func TestDatabaseEnvFallback(t *testing.T) {
	t.Setenv("XUI_DB_TYPE", "postgres")
	t.Setenv("XUI_DB_DSN", "postgres://env@127.0.0.1/xui")

	cfg, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("load without config file: %v", err)
	}
	if cfg.ResolvedBackend() != BackendPostgres || cfg.DatabaseDSN != "postgres://env@127.0.0.1/xui" {
		t.Fatalf("env fallback not applied: %#v", cfg)
	}

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"database_backend":"sqlite","database_path":"/tmp/x-ui.db"}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.ResolvedBackend() != BackendSQLite {
		t.Fatalf("explicit file backend overridden by env: %s", cfg.ResolvedBackend())
	}
}

func TestPanelEnvFileFallback(t *testing.T) {
	t.Setenv("XUI_DB_TYPE", "")
	t.Setenv("XUI_DB_DSN", "")

	dir := t.TempDir()
	panelFile := filepath.Join(dir, "x-ui")
	data := "XRAY_VMESS_AEAD_FORCED=false\n" +
		"# database settings\n" +
		"XUI_DB_TYPE=postgres\n" +
		`XUI_DB_DSN="host=127.0.0.1 port=5432 user=xui password=secret dbname=x-ui sslmode=disable"` + "\n"
	if err := os.WriteFile(panelFile, []byte(data), 0o644); err != nil {
		t.Fatalf("write panel env: %v", err)
	}

	original := panelEnvFilePaths
	panelEnvFilePaths = []string{filepath.Join(dir, "does-not-exist"), panelFile}
	t.Cleanup(func() { panelEnvFilePaths = original })

	cfg, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("load without config file: %v", err)
	}
	if cfg.ResolvedBackend() != BackendPostgres {
		t.Fatalf("panel env file not applied: %s", cfg.ResolvedBackend())
	}
	if cfg.DatabaseDSN != "host=127.0.0.1 port=5432 user=xui password=secret dbname=x-ui sslmode=disable" {
		t.Fatalf("panel env dsn = %q", cfg.DatabaseDSN)
	}

	// A process environment value wins over the panel file.
	t.Setenv("XUI_DB_DSN", "postgres://env@127.0.0.1/xui")
	cfg, err = Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("load with env override: %v", err)
	}
	if cfg.DatabaseDSN != "postgres://env@127.0.0.1/xui" {
		t.Fatalf("process env should win over panel file: %q", cfg.DatabaseDSN)
	}

	// An explicit config file still wins over both.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"database_backend":"sqlite","database_path":"/tmp/x-ui.db"}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("load explicit config: %v", err)
	}
	if cfg.ResolvedBackend() != BackendSQLite {
		t.Fatalf("explicit file backend overridden by panel env: %s", cfg.ResolvedBackend())
	}
}

func TestReadPanelEnvValues(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	if err := os.WriteFile(first, []byte("XUI_DB_TYPE=postgres\r\nexport XUI_DB_DSN='postgres://a@h/x'\n"), 0o644); err != nil {
		t.Fatalf("write first: %v", err)
	}
	if err := os.WriteFile(second, []byte("XUI_DB_DSN=postgres://b@h/x\nXUI_DB_TYPE=sqlite\n"), 0o644); err != nil {
		t.Fatalf("write second: %v", err)
	}

	values := readPanelEnvValues([]string{filepath.Join(dir, "missing"), first, second})
	if values["XUI_DB_TYPE"] != "postgres" {
		t.Fatalf("type = %q, want postgres from the first file", values["XUI_DB_TYPE"])
	}
	if values["XUI_DB_DSN"] != "postgres://a@h/x" {
		t.Fatalf("dsn = %q, want the first file value", values["XUI_DB_DSN"])
	}

	empty := readPanelEnvValues([]string{filepath.Join(dir, "missing")})
	if len(empty) != 0 {
		t.Fatalf("missing files returned values: %#v", empty)
	}
}

func TestAutoBackendFollowsPanelDatabaseType(t *testing.T) {
	original := panelEnvFilePaths
	panelEnvFilePaths = nil
	t.Cleanup(func() { panelEnvFilePaths = original })

	t.Setenv("XUI_DB_TYPE", "")
	t.Setenv("XUI_DB_DSN", "postgres://leftover@127.0.0.1/xui")
	cfg, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.ResolvedBackend() != BackendSQLite {
		t.Fatalf("XUI_DB_DSN without XUI_DB_TYPE selected %s, want sqlite", cfg.ResolvedBackend())
	}

	t.Setenv("XUI_DB_TYPE", "sqlite")
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"database_dsn":"postgres://file@127.0.0.1/xui"}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.ResolvedBackend() != BackendPostgres || cfg.DatabaseDSN != "postgres://file@127.0.0.1/xui" {
		t.Fatalf("config file DSN lost to the environment: backend=%s dsn=%q", cfg.ResolvedBackend(), cfg.DatabaseDSN)
	}
}

func TestFactorOnManagedNodeDefaultsOff(t *testing.T) {
	if Defaults().FactorOnManagedNode {
		t.Fatal("factor_on_managed_node must default to false")
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"factor_on_managed_node": true}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.FactorOnManagedNode {
		t.Fatal("factor_on_managed_node was not loaded")
	}
}

func TestInvalidDatabaseBackendIsRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"database_backend":"postgress"}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "invalid database_backend") {
		t.Fatalf("expected invalid database_backend error, got %v", err)
	}
}

func TestRedactDSNWithoutHost(t *testing.T) {
	redacted := RedactDSN("postgres://xui:secret@/x-ui?host=/var/run/postgresql")
	if strings.Contains(redacted, "secret") || !strings.Contains(redacted, "xui:REDACTED@") {
		t.Fatalf("hostless dsn not redacted: %s", redacted)
	}
}

func TestDatabaseLabelRedactsDSN(t *testing.T) {
	cfg := Defaults()
	cfg.DatabaseBackend = BackendPostgres
	cfg.DatabaseDSN = "postgres://xui:secret@127.0.0.1:5432/xui"
	if label := cfg.DatabaseLabel(); strings.Contains(label, "secret") {
		t.Fatalf("label leaked the password: %s", label)
	}
}

func TestDatabaseFolderFallbackFromEnvAndPanelFile(t *testing.T) {
	original := panelEnvFilePaths
	panelEnvFilePaths = nil
	t.Cleanup(func() { panelEnvFilePaths = original })

	t.Setenv("XUI_DB_TYPE", "")
	t.Setenv("XUI_DB_DSN", "")

	envFolder := filepath.Join(t.TempDir(), "env-db")
	t.Setenv("XUI_DB_FOLDER", envFolder)
	cfg, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("load with env XUI_DB_FOLDER: %v", err)
	}
	wantEnvPath := filepath.Join(envFolder, "x-ui.db")
	if cfg.ResolvedBackend() != BackendSQLite || cfg.DatabasePath != wantEnvPath {
		t.Fatalf("env folder = backend %s path %q, want sqlite %q", cfg.ResolvedBackend(), cfg.DatabasePath, wantEnvPath)
	}

	// An explicit database_path in config.json wins over XUI_DB_FOLDER.
	explicitPath := filepath.Join(t.TempDir(), "explicit.db")
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(`{"database_path":"`+explicitPath+`"}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err = Load(configPath)
	if err != nil {
		t.Fatalf("load explicit path: %v", err)
	}
	if cfg.DatabasePath != explicitPath {
		t.Fatalf("explicit database_path = %q, want %q", cfg.DatabasePath, explicitPath)
	}

	// Without process env or explicit path, XUI_DB_FOLDER comes from the panel env file.
	t.Setenv("XUI_DB_FOLDER", "")
	panelFolder := filepath.Join(t.TempDir(), "panel-db")
	panelFile := filepath.Join(t.TempDir(), "x-ui")
	if err := os.WriteFile(panelFile, []byte("export XUI_DB_FOLDER=\""+panelFolder+"\"\n"), 0o644); err != nil {
		t.Fatalf("write panel env: %v", err)
	}
	panelEnvFilePaths = []string{panelFile}

	cfg, err = Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("load with panel XUI_DB_FOLDER: %v", err)
	}
	wantPanelPath := filepath.Join(panelFolder, "x-ui.db")
	if cfg.DatabasePath != wantPanelPath {
		t.Fatalf("panel XUI_DB_FOLDER path = %q, want %q", cfg.DatabasePath, wantPanelPath)
	}

	// XUI_DB_FOLDER is ignored when XUI_DB_TYPE=postgres is active.
	t.Setenv("XUI_DB_TYPE", "postgres")
	t.Setenv("XUI_DB_DSN", "postgres://env@127.0.0.1/xui")
	cfg, err = Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("load postgres with XUI_DB_FOLDER: %v", err)
	}
	if cfg.ResolvedBackend() != BackendPostgres {
		t.Fatalf("backend = %s, want postgres", cfg.ResolvedBackend())
	}

	// The packaged default config leaves database_path unset so XUI_DB_FOLDER applies.
	t.Setenv("XUI_DB_TYPE", "")
	t.Setenv("XUI_DB_DSN", "")
	t.Setenv("XUI_DB_FOLDER", envFolder)
	cfg, err = Load(filepath.Join("..", "..", "config", "config.json"))
	if err != nil {
		t.Fatalf("load packaged config: %v", err)
	}
	if cfg.DatabasePath != wantEnvPath {
		t.Fatalf("packaged config path = %q, want %q", cfg.DatabasePath, wantEnvPath)
	}
}

func TestMultiInboundPolicyConfig(t *testing.T) {
	if Defaults().MultiInboundPolicy != MultiInboundSkip {
		t.Fatalf("default multi_inbound_policy = %q, want skip", Defaults().MultiInboundPolicy)
	}
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"skip", MultiInboundSkip},
		{"min", MultiInboundMin},
		{"max", MultiInboundMax},
		{"MAX", MultiInboundMax},
	} {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(`{"multi_inbound_policy":"`+tc.raw+`"}`), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("load %q: %v", tc.raw, err)
		}
		if cfg.MultiInboundPolicy != tc.want {
			t.Fatalf("load %q = %q, want %q", tc.raw, cfg.MultiInboundPolicy, tc.want)
		}
	}

	badPath := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"multi_inbound_policy":"avg"}`), 0o600); err != nil {
		t.Fatalf("write bad config: %v", err)
	}
	if _, err := Load(badPath); err == nil || !strings.Contains(err.Error(), "invalid multi_inbound_policy") {
		t.Fatalf("expected invalid multi_inbound_policy error, got %v", err)
	}

	cfg, err := Load(filepath.Join("..", "..", "config", "config.json"))
	if err != nil {
		t.Fatalf("load packaged config: %v", err)
	}
	if cfg.MultiInboundPolicy != MultiInboundSkip {
		t.Fatalf("packaged multi_inbound_policy = %q, want skip", cfg.MultiInboundPolicy)
	}
}
