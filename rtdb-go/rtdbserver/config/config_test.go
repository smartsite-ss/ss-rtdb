// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// clearEnv removes every RTDB_* variable the loader may consult for the duration of the test.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "RTDB_") {
			name := entry[:strings.IndexByte(entry, '=')]
			t.Setenv(name, "")
		}
	}
	// Empty strings are treated as unset by the loader, but be explicit for boolean flags where
	// LookupEnv succeeds with "" (ParseBool fails and the overlay is skipped, so this is safe).
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	config, _, err := Load("")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	// Spot checks mirroring spec/config/rtdb-server.schema.json defaults.
	checks := []struct {
		name string
		got  any
		want any
	}{
		{"port", config.Port, 6180},
		{"host", config.Host, "127.0.0.1"},
		{"dataDir", config.DataDir, "./rtdb-data"},
		{"auth.enabled", config.AuthEnabled, false},
		{"auth.mode", config.AuthMode, "token"},
		{"auth.tokenFile", config.AuthTokenFile, "./rtdb.token"},
		{"auth.bootstrapUsername", config.AuthBootstrapUser, "admin"},
		{"auth.bootstrapPassword", config.AuthBootstrapPass, "admin"},
		{"admin.enabled", config.AdminEnabled, true},
		{"compat.influx.enabled", config.CompatInfluxEnabled, true},
		{"compat.influx.tagFolding", config.CompatInfluxTagFolding, "metric"},
		{"compat.influx.duplicatePolicy", config.CompatInfluxDuplicatePolicy, "last"},
		{"compat.influx.maxBodyBytes", config.CompatInfluxMaxBodyBytes, int64(26_214_400)},
		{"compat.influx.influxql", config.CompatInfluxInfluxQL, "read-only"},
		{"compat.influx.versionHeader", config.CompatInfluxVersionHeader, "2.7.8"},
		{"write.walEnabled", config.WALDisabled, false},
		{"write.fsyncPolicy", config.FsyncPolicy, "wal"},
		{"write.blockTargetPoints", config.BlockTargetPoints, 16384},
		{"write.flushIntervalMs", config.FlushIntervalMs, 5000},
		{"storage.segment.maxBytes", config.SegmentMaxBytes, int64(209_715_200)},
		{"cache.blocks", config.CacheBlocks, 256},
		{"query.defaultLimit", config.QueryDefaultLimit, 100_000},
		{"http.maxBodyBytes", config.HTTPMaxBodyBytes, int64(67_108_864)},
		{"log.level", config.LogLevel, "info"},
		{"quality.store", config.QualityStore, "all"},
		{"monitor.diskPath", config.MonitorDiskPath, ""},
		{"monitor.diskWarnPercent", config.MonitorDiskWarnPercent, 70},
		{"monitor.diskCriticalPercent", config.MonitorDiskCriticalPct, 80},
	}
	for _, check := range checks {
		if check.got != check.want {
			t.Errorf("%s = %v, want %v", check.name, check.got, check.want)
		}
	}
	if len(config.CorsAllowedOrigins) != 0 {
		t.Errorf("cors.allowedOrigins = %v, want empty", config.CorsAllowedOrigins)
	}
}

func TestMonitorSectionAndClamp(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "rtdb-server.json")
	content := `{"monitor": {"diskPath": "/home", "diskWarnPercent": 65, "diskCriticalPercent": 85}}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	config, _, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if config.MonitorDiskPath != "/home" || config.MonitorDiskWarnPercent != 65 || config.MonitorDiskCriticalPct != 85 {
		t.Fatalf("monitor section not applied: path=%q warn=%d critical=%d",
			config.MonitorDiskPath, config.MonitorDiskWarnPercent, config.MonitorDiskCriticalPct)
	}

	outOfRange := filepath.Join(dir, "out-of-range.json")
	if err := os.WriteFile(outOfRange, []byte(`{"monitor": {"diskWarnPercent": 0, "diskCriticalPercent": 150}}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	clamped, _, err := Load(outOfRange)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if clamped.MonitorDiskWarnPercent != 1 || clamped.MonitorDiskCriticalPct != 100 {
		t.Fatalf("monitor clamp: warn=%d critical=%d, want 1/100",
			clamped.MonitorDiskWarnPercent, clamped.MonitorDiskCriticalPct)
	}
}

func TestLoadConfigFile(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "rtdb-server.json")
	content := `{
		"port": 6190,
		"dataDir": "./demo-data",
		"quality": {"store": "good", "onReject": "drop"},
		"auth": {"enabled": false, "mode": "basic", "bootstrapUsername": "root"},
		"admin": {"exposePaths": true},
		"cors": {"allowedOrigins": ["https://a.example", "https://b.example"]},
		"compat": {"influx": {"enabled": false, "metricPrefix": "influx_", "cardinalityWarnThreshold": 5000}},
		"write": {"walEnabled": false, "blockTargetPoints": 8192},
		"storage": {"segment": {"maxPerDay": 50}},
		"cache": {"fdGroups": 8},
		"query": {"defaultLimit": 5000},
		"http": {"maxBodyBytes": 1048576},
		"log": {"level": "debug"}
	}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	config, _, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if config.ConfigFile != path {
		t.Errorf("ConfigFile = %q, want %q", config.ConfigFile, path)
	}
	if config.Port != 6190 || config.DataDir != "./demo-data" {
		t.Errorf("top-level keys not applied: port=%d dataDir=%q", config.Port, config.DataDir)
	}
	if config.QualityStore != "good" || config.QualityOnReject != "drop" {
		t.Errorf("quality section not applied: %s/%s", config.QualityStore, config.QualityOnReject)
	}
	if config.AuthEnabled || config.AuthMode != "basic" || config.AuthBootstrapUser != "root" {
		t.Errorf("auth section not applied: enabled=%t mode=%s user=%s",
			config.AuthEnabled, config.AuthMode, config.AuthBootstrapUser)
	}
	if !config.AdminExposePaths {
		t.Error("admin.exposePaths not applied")
	}
	wantOrigins := []string{"https://a.example", "https://b.example"}
	if len(config.CorsAllowedOrigins) != 2 || config.CorsAllowedOrigins[0] != wantOrigins[0] ||
		config.CorsAllowedOrigins[1] != wantOrigins[1] {
		t.Errorf("cors.allowedOrigins = %v, want %v", config.CorsAllowedOrigins, wantOrigins)
	}
	if config.CompatInfluxEnabled || config.CompatInfluxMetricPrefix != "influx_" ||
		config.CompatInfluxCardinalityWarn != 5000 {
		t.Errorf("compat.influx section not applied: enabled=%t prefix=%q warn=%d",
			config.CompatInfluxEnabled, config.CompatInfluxMetricPrefix, config.CompatInfluxCardinalityWarn)
	}
	if !config.WALDisabled || config.BlockTargetPoints != 8192 {
		t.Errorf("write section not applied: walDisabled=%t blockTargetPoints=%d",
			config.WALDisabled, config.BlockTargetPoints)
	}
	if config.SegmentMaxPerDay != 50 || config.CacheFdGroups != 8 ||
		config.QueryDefaultLimit != 5000 || config.HTTPMaxBodyBytes != 1_048_576 ||
		config.LogLevel != "debug" {
		t.Errorf("late sections not applied: segPerDay=%d fdGroups=%d limit=%d body=%d log=%s",
			config.SegmentMaxPerDay, config.CacheFdGroups, config.QueryDefaultLimit,
			config.HTTPMaxBodyBytes, config.LogLevel)
	}
	// Untouched keys keep the built-in defaults.
	if config.Host != "127.0.0.1" || config.FlushIntervalMs != 5000 {
		t.Errorf("absent keys must keep defaults: host=%q flush=%d", config.Host, config.FlushIntervalMs)
	}
}

func TestLoadMissingConfigFile(t *testing.T) {
	clearEnv(t)
	_, _, err := Load(filepath.Join(t.TempDir(), "nope.json"))
	if err == nil {
		t.Fatal("Load() with a missing explicit file must fail")
	}
}

func TestLoadInvalidConfigJSON(t *testing.T) {
	clearEnv(t)
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	_, _, err := Load(path)
	if err == nil {
		t.Fatal("Load() with invalid JSON must fail")
	}
}

func TestEnvironmentOverrides(t *testing.T) {
	clearEnv(t)
	t.Setenv("RTDB_PORT", "6200")
	t.Setenv("RTDB_DATA_DIR", "./env-data")
	t.Setenv("RTDB_AUTH_ENABLED", "false")
	t.Setenv("RTDB_ADMIN_ENABLED", "false")
	t.Setenv("RTDB_COMPAT_INFLUX_METRIC_PREFIX", "env_")
	t.Setenv("RTDB_COMPAT_INFLUX_TAG_FOLDING", "ignore")
	t.Setenv("RTDB_WRITE_WAL_ENABLED", "false")
	t.Setenv("RTDB_LOG_LEVEL", "warn")
	t.Setenv("RTDB_TOKEN", "secret-token")
	t.Setenv("RTDB_CORS_ALLOWED_ORIGINS", "https://c.example,https://d.example")
	config, _, err := Load("")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	// Default host 127.0.0.1 is loopback, so auth disabled passes validation.
	if config.Port != 6200 || config.DataDir != "./env-data" {
		t.Errorf("basic env overlay failed: port=%d dataDir=%q", config.Port, config.DataDir)
	}
	if config.AuthEnabled || config.AdminEnabled {
		t.Error("boolean env overlays failed: auth/admin must be disabled")
	}
	if config.CompatInfluxMetricPrefix != "env_" || config.CompatInfluxTagFolding != "ignore" {
		t.Errorf("compat env overlay failed: prefix=%q folding=%q",
			config.CompatInfluxMetricPrefix, config.CompatInfluxTagFolding)
	}
	if !config.WALDisabled {
		t.Error("RTDB_WRITE_WAL_ENABLED=false must set WALDisabled=true")
	}
	if config.LogLevel != "warn" {
		t.Errorf("log.level = %q, want warn", config.LogLevel)
	}
	if config.AuthToken != "secret-token" {
		t.Errorf("auth.token = %q, want secret-token", config.AuthToken)
	}
	wantOrigins := []string{"https://c.example", "https://d.example"}
	if len(config.CorsAllowedOrigins) != 2 || config.CorsAllowedOrigins[0] != wantOrigins[0] {
		t.Errorf("cors.allowedOrigins = %v, want %v", config.CorsAllowedOrigins, wantOrigins)
	}
}

func TestEnvironmentAuthDisabledLoopback(t *testing.T) {
	clearEnv(t)
	t.Setenv("RTDB_AUTH_ENABLED", "false")
	// Default host 127.0.0.1 is loopback: auth disabled is allowed.
	config, _, err := Load("")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if config.AuthEnabled {
		t.Error("auth disabled not applied on loopback host")
	}
}

func TestNonLoopbackRequiresAuth(t *testing.T) {
	clearEnv(t)
	t.Setenv("RTDB_HOST", "192.168.1.10")
	t.Setenv("RTDB_AUTH_ENABLED", "false")
	_, _, err := Load("")
	if err == nil {
		t.Fatal("auth.enabled=false on a non-loopback host must fail validation (E_AUTH)")
	}
}

func TestEnumValidationRejectsUnknownValues(t *testing.T) {
	cases := []struct {
		name   string
		config Config
	}{
		{"quality.store", func() Config { c := defaults; c.QualityStore = "none"; return c }()},
		{"quality.onReject", func() Config { c := defaults; c.QualityOnReject = "ignore"; return c }()},
		{"auth.mode", func() Config { c := defaults; c.AuthMode = "jwt"; return c }()}, {"fsyncPolicy", func() Config { c := defaults; c.FsyncPolicy = "always"; return c }()},
		{"compat.influx.tagFolding", func() Config {
			c := defaults
			c.CompatInfluxTagFolding = "drop"
			return c
		}()},
		{"compat.influx.fieldFolding", func() Config {
			c := defaults
			c.CompatInfluxFieldFolding = "tag"
			return c
		}()},
		{"compat.influx.duplicatePolicy", func() Config {
			c := defaults
			c.CompatInfluxDuplicatePolicy = "merge"
			return c
		}()}, {"compat.influx.influxql", func() Config {
			c := defaults
			c.CompatInfluxInfluxQL = "full"
			return c
		}()},
		{"log.level", func() Config { c := defaults; c.LogLevel = "trace"; return c }()},
		{"empty dataDir", func() Config { c := defaults; c.DataDir = ""; return c }()},
	}
	for _, testCase := range cases {
		err := testCase.config.validate()
		if err == nil {
			t.Errorf("%s: unknown enum value must be rejected", testCase.name)
		}
	}
}

func TestEnumValidationAcceptsKnownValues(t *testing.T) {
	if err := defaults.validate(); err != nil {
		t.Errorf("defaults validate() error = %v", err)
	}
	authOff := defaults
	authOff.AuthEnabled = false
	if err := authOff.validate(); err != nil {
		t.Errorf("auth off on loopback validate() error = %v", err)
	}
}

func TestClamps(t *testing.T) {
	clearEnv(t)
	path := filepath.Join(t.TempDir(), "clamped.json")
	content := `{
		"retentionDays": 99999,
		"write": {"blockTargetPoints": 1, "blockMinPoints": 1, "flushIntervalMs": 999999, "maxBufferBytes": 1, "maxPendingPoints": 1, "maxBatch": 999999999},
		"storage": {"segment": {"maxBytes": 1, "maxPerDay": 9999}},
		"cache": {"blocks": 1, "fdGroups": 1},
		"query": {"defaultLimit": 0},
		"http": {"maxBodyBytes": 0},
		"compat": {"influx": {"maxBodyBytes": 0, "cardinalityWarnThreshold": 999999999}}
	}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	config, _, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	checks := []struct {
		name string
		got  int64
		min  int64
		max  int64
	}{
		{"retentionDays", int64(config.RetentionDays), 0, 3650},
		{"blockTargetPoints", int64(config.BlockTargetPoints), 4096, 65536},
		{"blockMinPoints", int64(config.BlockMinPoints), 64, 65536},
		{"flushIntervalMs", int64(config.FlushIntervalMs), 200, 60000},
		{"maxBufferBytes", config.MaxBufferBytes, 16_777_216, 2_147_483_648},
		{"maxPendingPoints", int64(config.MaxPendingPoints), 100_000, 10_000_000},
		{"maxBatch", int64(config.WriteMaxBatch), 1, 10_000_000},
		{"segmentMaxBytes", config.SegmentMaxBytes, 16_777_216, 4_294_967_296},
		{"segmentMaxPerDay", int64(config.SegmentMaxPerDay), 1, 1000},
		{"cacheBlocks", int64(config.CacheBlocks), 16, 4096},
		{"cacheFdGroups", int64(config.CacheFdGroups), 4, 256},
		{"defaultLimit", int64(config.QueryDefaultLimit), 1, 10_000_000},
		{"httpMaxBodyBytes", config.HTTPMaxBodyBytes, 1, 1 << 31},
		{"compatMaxBodyBytes", config.CompatInfluxMaxBodyBytes, 1, 1 << 31},
		{"cardinalityWarn", config.CompatInfluxCardinalityWarn, 0, 10_000_000},
	}
	for _, check := range checks {
		if check.got < check.min || check.got > check.max {
			t.Errorf("%s = %d, want within [%d, %d]", check.name, check.got, check.min, check.max)
		}
	}
}

func TestConfigFileEnvPrecedence(t *testing.T) {
	clearEnv(t)
	t.Chdir(t.TempDir())
	path := filepath.Join("conf", "rtdb-server.json")
	if err := os.MkdirAll("conf", 0o755); err != nil {
		t.Fatalf("mkdir conf: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"port": 6190, "dataDir": "./file-data"}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("RTDB_PORT", "6201")
	t.Setenv("RTDB_DATA_DIR", "")
	config, _, err := Load("")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if config.ConfigFile != path {
		t.Errorf("conf/rtdb-server.json fallback not picked up (expected %q, got %q)", path, config.ConfigFile)
	}
	if config.Port != 6201 {
		t.Errorf("environment must win over the file: port=%d, want 6201", config.Port)
	}
	if config.DataDir != "./file-data" {
		t.Errorf("empty RTDB_DATA_DIR must keep the file value, got %q", config.DataDir)
	}
}

func TestRTDBConfigEnvSelectsFile(t *testing.T) {
	clearEnv(t)
	path := filepath.Join(t.TempDir(), "via-env.json")
	if err := os.WriteFile(path, []byte(`{"log": {"level": "error"}}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("RTDB_CONFIG", path)
	config, _, err := Load("")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if config.ConfigFile != path || config.LogLevel != "error" {
		t.Errorf("RTDB_CONFIG not applied: file=%q level=%q", config.ConfigFile, config.LogLevel)
	}
}

func TestIsLoopbackHost(t *testing.T) {
	loopback := []string{"127.0.0.1", "127.9.9.9", "localhost", "LOCALHOST", "::1", "[::1]"}
	nonLoopback := []string{"", "0.0.0.0", "::", "192.168.1.10", "example.com"}
	for _, host := range loopback {
		if !isLoopbackHost(host) {
			t.Errorf("isLoopbackHost(%q) = false, want true", host)
		}
	}
	for _, host := range nonLoopback {
		if isLoopbackHost(host) {
			t.Errorf("isLoopbackHost(%q) = true, want false", host)
		}
	}
}

func TestRollupDefaultsEnvAndClamp(t *testing.T) {
	clearEnv(t)
	config, _, err := Load("")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if config.RollupEnabled || config.RollupTargetDatabase != "rollup" || len(config.RollupSourceDatabases) != 0 ||
		config.RollupWindowMs != 60_000 || config.RollupIntervalMs != 60_000 || config.RollupLookbackWindows != 3 ||
		config.RollupAggregate != "avg" {
		t.Fatalf("rollup defaults: %+v", config)
	}
	t.Setenv("RTDB_ROLLUP_ENABLED", "true")
	t.Setenv("RTDB_ROLLUP_TARGET_DATABASE", "summary")
	t.Setenv("RTDB_ROLLUP_SOURCE_DATABASES", "alpha, beta")
	t.Setenv("RTDB_ROLLUP_WINDOW_MS", "100")
	t.Setenv("RTDB_ROLLUP_INTERVAL_MS", "999999999")
	t.Setenv("RTDB_ROLLUP_LOOKBACK_WINDOWS", "5000")
	t.Setenv("RTDB_ROLLUP_AGGREGATE", "max")
	loaded, _, err := Load("")
	if err != nil {
		t.Fatalf("Load() with env error = %v", err)
	}
	if !loaded.RollupEnabled || loaded.RollupTargetDatabase != "summary" ||
		len(loaded.RollupSourceDatabases) != 2 || loaded.RollupSourceDatabases[0] != "alpha" ||
		loaded.RollupSourceDatabases[1] != "beta" {
		t.Fatalf("rollup env: %+v", loaded)
	}
	if loaded.RollupWindowMs != 1_000 || loaded.RollupIntervalMs != 3_600_000 ||
		loaded.RollupLookbackWindows != 1_440 || loaded.RollupAggregate != "max" {
		t.Fatalf("rollup clamps: %+v", loaded)
	}
}

func TestWriteFormatVersionConfig(t *testing.T) {
	clearEnv(t)
	defaults, _, err := Load("")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if defaults.WriteFormatVersion != 1 || !defaults.WriteReceivedTime {
		t.Fatalf("write defaults: formatVersion=%d receivedTime=%t",
			defaults.WriteFormatVersion, defaults.WriteReceivedTime)
	}

	dir := t.TempDir()
	writeConfig := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write config: %v", err)
		}
		return path
	}

	v2, _, err := Load(writeConfig("v2.json", `{"write":{"formatVersion":2,"receivedTime":false}}`))
	if err != nil {
		t.Fatalf("Load(v2) error = %v", err)
	}
	if v2.WriteFormatVersion != 2 || v2.WriteReceivedTime {
		t.Fatalf("write file config: formatVersion=%d receivedTime=%t",
			v2.WriteFormatVersion, v2.WriteReceivedTime)
	}

	invalid, _, err := Load(writeConfig("invalid.json", `{"write":{"formatVersion":3}}`))
	if err != nil {
		t.Fatalf("Load(invalid) error = %v", err)
	}
	if invalid.WriteFormatVersion != 1 {
		t.Fatalf("formatVersion 3 must fall back to 1, got %d", invalid.WriteFormatVersion)
	}

	t.Setenv("RTDB_WRITE_FORMAT_VERSION", "2")
	t.Setenv("RTDB_WRITE_RECEIVED_TIME", "false")
	fromEnv, _, err := Load("")
	if err != nil {
		t.Fatalf("Load(env) error = %v", err)
	}
	if fromEnv.WriteFormatVersion != 2 || fromEnv.WriteReceivedTime {
		t.Fatalf("write env config: formatVersion=%d receivedTime=%t",
			fromEnv.WriteFormatVersion, fromEnv.WriteReceivedTime)
	}

	t.Setenv("RTDB_WRITE_FORMAT_VERSION", "9")
	invalidEnv, _, err := Load("")
	if err != nil {
		t.Fatalf("Load(invalid env) error = %v", err)
	}
	if invalidEnv.WriteFormatVersion != 1 {
		t.Fatalf("env formatVersion 9 must fall back to 1, got %d", invalidEnv.WriteFormatVersion)
	}
}
