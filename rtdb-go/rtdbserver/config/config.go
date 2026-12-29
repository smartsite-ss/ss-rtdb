// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package config loads the rtdb-server runtime configuration: built-in defaults, an optional JSON
// file (RTDB_CONFIG / --config / conf/rtdb-server.json), environment overlays and validation. The
// key set and defaults mirror spec/config/rtdb-server.schema.json (CFG-01..12).
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// Config is the effective server configuration. Field order mirrors the schema sections.
type Config struct {
	Port       int
	Host       string
	DataDir    string
	ConfigFile string

	RetentionDays       int
	ArchiveDir          string
	ArchiveBeforeDelete bool

	QualityStore    string
	QualityOnReject string

	AuthEnabled       bool
	AuthMode          string
	AuthToken         string
	AuthTokenFile     string
	AuthUsername      string
	AuthPassword      string
	AuthPasswordHash  string
	AuthBootstrapUser string
	AuthBootstrapPass string
	AuthWriteScope    bool
	AuthQueryScope    bool
	AuthUsersFile     string
	AuthTokensFile    string

	AdminEnabled     bool
	AdminStaticDir   string
	AdminExposePaths bool

	CorsAllowedOrigins []string

	MonitorDiskPath        string
	MonitorDiskWarnPercent int
	MonitorDiskCriticalPct int

	RollupEnabled         bool
	RollupTargetDatabase  string
	RollupSourceDatabases []string
	RollupWindowMs        int
	RollupIntervalMs      int
	RollupLookbackWindows int
	RollupAggregate       string

	CompatInfluxEnabled               bool
	CompatInfluxMetricPrefix          string
	CompatInfluxTagFolding            string
	CompatInfluxFieldFolding          string
	CompatInfluxDuplicatePolicy       string
	CompatInfluxMaxBodyBytes          int64
	CompatInfluxDefaultOrg            string
	CompatInfluxAllowQueryCredentials bool
	CompatInfluxRejectNoSync          bool
	CompatInfluxInfluxQL              string
	CompatInfluxVersionHeader         string
	CompatInfluxCardinalityWarn       int64

	WALDisabled        bool
	WriteReceivedTime  bool
	WriteFormatVersion int
	FsyncPolicy        string
	BlockTargetPoints  int
	BlockMinPoints     int
	FlushIntervalMs    int
	MaxBufferBytes     int64
	MaxPendingPoints   int
	WriteMaxBatch      int
	WriteMinFreeBytes  int64

	SegmentMaxBytes  int64
	SegmentMaxPerDay int

	CacheBlocks   int
	CacheFdGroups int

	QueryDefaultLimit int

	HTTPMaxBodyBytes int64

	LogLevel string
}

// defaults mirrors the built-in defaults of spec/config/rtdb-server.schema.json.
var defaults = Config{
	Port:       6180,
	Host:       "127.0.0.1",
	DataDir:    "./rtdb-data",
	ConfigFile: "",

	RetentionDays:       0,
	ArchiveDir:          "",
	ArchiveBeforeDelete: false,

	QualityStore:    "all",
	QualityOnReject: "reject",

	AuthEnabled:       false,
	AuthMode:          "token",
	AuthToken:         "",
	AuthTokenFile:     "./rtdb.token",
	AuthUsername:      "admin",
	AuthBootstrapUser: "admin",
	AuthBootstrapPass: "admin",
	AuthWriteScope:    true,
	AuthQueryScope:    true,

	AdminEnabled:     true,
	AdminStaticDir:   "",
	AdminExposePaths: false,

	MonitorDiskPath:        "",
	MonitorDiskWarnPercent: 70,
	MonitorDiskCriticalPct: 80,

	RollupEnabled:         false,
	RollupTargetDatabase:  "rollup",
	RollupSourceDatabases: []string{},
	RollupWindowMs:        60_000,
	RollupIntervalMs:      60_000,
	RollupLookbackWindows: 3,
	RollupAggregate:       "avg",

	CompatInfluxEnabled:         true,
	CompatInfluxTagFolding:      "metric",
	CompatInfluxFieldFolding:    "metric",
	CompatInfluxDuplicatePolicy: "last",
	CompatInfluxMaxBodyBytes:    26_214_400,
	CompatInfluxInfluxQL:        "read-only",
	CompatInfluxVersionHeader:   "2.7.8",
	CompatInfluxCardinalityWarn: 100_000,

	WALDisabled:        false,
	WriteReceivedTime:  true,
	WriteFormatVersion: 2,
	FsyncPolicy:        "wal",
	BlockTargetPoints:  16384,
	BlockMinPoints:     1024,
	FlushIntervalMs:    5000,
	MaxBufferBytes:     268_435_456,
	MaxPendingPoints:   2_000_000,
	WriteMaxBatch:      1_000_000,
	WriteMinFreeBytes:  0,

	SegmentMaxBytes:  209_715_200,
	SegmentMaxPerDay: 1000,

	CacheBlocks:   256,
	CacheFdGroups: 32,

	QueryDefaultLimit: 100_000,

	HTTPMaxBodyBytes: 67_108_864,

	LogLevel: "info",
}

// clamp ranges (spec/format/constants.json#engineClamps plus the server-side ranges).
type bounds struct {
	min int64
	max int64
}

var clamps = map[string]bounds{
	"retentionDays":       {0, 3650},
	"blockTargetPoints":   {4096, 65536},
	"blockMinPoints":      {64, 65536},
	"flushIntervalMs":     {200, 60000},
	"maxBufferBytes":      {16_777_216, 2_147_483_648},
	"maxPendingPoints":    {100_000, 10_000_000},
	"cacheBlocks":         {16, 4096},
	"cacheFdGroups":       {4, 256},
	"segmentMaxPerDay":    {1, 1000},
	"segmentMaxBytes":     {16_777_216, 4_294_967_296},
	"maxBodyBytes":        {1, 1 << 31},
	"maxBatch":            {1, 10_000_000},
	"cardinalityWarn":     {0, 10_000_000},
	"defaultLimit":        {1, 10_000_000},
	"compatMaxBodyBytes":  {1, 1 << 31},
	"monitorDiskWarn":     {1, 100},
	"monitorDiskCritical": {1, 100},
	"minFreeBytes":        {0, 1 << 50},
	"rollupWindowMs":      {1_000, 86_400_000},
	"rollupIntervalMs":    {1_000, 3_600_000},
	"rollupLookback":      {1, 1_440},
}

// Default returns a copy of the built-in defaults (the Load starting point).
func Default() Config {
	return defaults
}

// Load resolves the configuration in the documented order: defaults -> config file -> environment
// -> (command-line values are applied by the caller through overrides). `explicitConfig` is the
// --config / RTDB_CONFIG value; when set it replaces the working-directory conf file.
func Load(explicitConfig string) (Config, []string, error) {
	config := defaults

	filePath := explicitConfig
	if filePath == "" {
		filePath = os.Getenv("RTDB_CONFIG")
	}
	if filePath == "" {
		candidate := filepath.Join("conf", "rtdb-server.json")
		if fileExists(candidate) {
			filePath = candidate
		}
	}
	warnings := []string{}
	if filePath != "" {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return config, warnings, rtdberrors.Wrap(rtdberrors.CodeIO, err, "config: read %s", filePath)
		}
		if err := applyConfigFile(&config, raw); err != nil {
			return config, warnings, err
		}
		config.ConfigFile = filePath
	}
	applyEnvironment(&config)
	config.normalize(explicitConfig != "" || os.Getenv("RTDB_CONFIG") != "")
	if err := config.validate(); err != nil {
		return config, warnings, err
	}
	return config, warnings, nil
}

// configFile is the JSON shape of rtdb-server.json (spec/config/rtdb-server.schema.json). Pointer
// fields distinguish "key absent" (keep the built-in default) from explicit zero values.
type configFile struct {
	Port    *int    `json:"port"`
	Host    *string `json:"host"`
	DataDir *string `json:"dataDir"`

	RetentionDays       *int    `json:"retentionDays"`
	ArchiveDir          *string `json:"archiveDir"`
	ArchiveBeforeDelete *bool   `json:"archiveBeforeDelete"`

	Quality *struct {
		Store    *string `json:"store"`
		OnReject *string `json:"onReject"`
	} `json:"quality"`

	Auth *struct {
		Enabled           *bool   `json:"enabled"`
		Mode              *string `json:"mode"`
		Token             *string `json:"token"`
		TokenFile         *string `json:"tokenFile"`
		Username          *string `json:"username"`
		Password          *string `json:"password"`
		PasswordHash      *string `json:"passwordHash"`
		BootstrapUsername *string `json:"bootstrapUsername"`
		BootstrapPassword *string `json:"bootstrapPassword"`
		Write             *bool   `json:"write"`
		Query             *bool   `json:"query"`
		UsersFile         *string `json:"usersFile"`
		TokensFile        *string `json:"tokensFile"`
	} `json:"auth"`

	Admin *struct {
		Enabled     *bool   `json:"enabled"`
		StaticDir   *string `json:"staticDir"`
		ExposePaths *bool   `json:"exposePaths"`
	} `json:"admin"`

	Cors *struct {
		AllowedOrigins *[]string `json:"allowedOrigins"`
	} `json:"cors"`

	Monitor *struct {
		DiskPath        *string `json:"diskPath"`
		DiskWarnPercent *int    `json:"diskWarnPercent"`
		DiskCriticalPct *int    `json:"diskCriticalPercent"`
	} `json:"monitor"`

	Rollup *struct {
		Enabled         *bool     `json:"enabled"`
		TargetDatabase  *string   `json:"targetDatabase"`
		SourceDatabases *[]string `json:"sourceDatabases"`
		WindowMs        *int      `json:"windowMs"`
		IntervalMs      *int      `json:"intervalMs"`
		LookbackWindows *int      `json:"lookbackWindows"`
		Aggregate       *string   `json:"aggregate"`
	} `json:"rollup"`

	Compat *struct {
		Influx *struct {
			Enabled               *bool   `json:"enabled"`
			MetricPrefix          *string `json:"metricPrefix"`
			TagFolding            *string `json:"tagFolding"`
			FieldFolding          *string `json:"fieldFolding"`
			DuplicatePolicy       *string `json:"duplicatePolicy"`
			MaxBodyBytes          *int64  `json:"maxBodyBytes"`
			DefaultOrg            *string `json:"defaultOrg"`
			AllowQueryCredentials *bool   `json:"allowQueryCredentials"`
			RejectNoSync          *bool   `json:"rejectNoSync"`
			InfluxQL              *string `json:"influxql"`
			VersionHeader         *string `json:"versionHeader"`
			CardinalityWarn       *int64  `json:"cardinalityWarnThreshold"`
		} `json:"influx"`
	} `json:"compat"`

	Write *struct {
		WALDisabled       *bool   `json:"walEnabled"`
		ReceivedTime      *bool   `json:"receivedTime"`
		FormatVersion     *int    `json:"formatVersion"`
		FsyncPolicy       *string `json:"fsyncPolicy"`
		BlockTargetPoints *int    `json:"blockTargetPoints"`
		BlockMinPoints    *int    `json:"blockMinPoints"`
		FlushIntervalMs   *int    `json:"flushIntervalMs"`
		MaxBufferBytes    *int64  `json:"maxBufferBytes"`
		MaxPendingPoints  *int    `json:"maxPendingPoints"`
		MaxBatch          *int    `json:"maxBatch"`
		MinFreeBytes      *int64  `json:"minFreeBytes"`
	} `json:"write"`

	Storage *struct {
		Segment *struct {
			MaxBytes  *int64 `json:"maxBytes"`
			MaxPerDay *int   `json:"maxPerDay"`
		} `json:"segment"`
	} `json:"storage"`

	Cache *struct {
		Blocks   *int `json:"blocks"`
		FdGroups *int `json:"fdGroups"`
	} `json:"cache"`

	Query *struct {
		DefaultLimit *int `json:"defaultLimit"`
	} `json:"query"`

	HTTP *struct {
		MaxBodyBytes *int64 `json:"maxBodyBytes"`
	} `json:"http"`

	Log *struct {
		Level *string `json:"level"`
	} `json:"log"`
}

// applyConfigFile merges a configuration JSON document over the current values.
func applyConfigFile(config *Config, raw []byte) error {
	var file configFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return rtdberrors.New(rtdberrors.CodeInternal,
			"config: invalid configuration JSON object: %v", err)
	}
	if file.Port != nil {
		config.Port = *file.Port
	}
	if file.Host != nil {
		config.Host = *file.Host
	}
	if file.DataDir != nil {
		config.DataDir = *file.DataDir
	}
	if file.RetentionDays != nil {
		config.RetentionDays = *file.RetentionDays
	}
	if file.ArchiveDir != nil {
		config.ArchiveDir = *file.ArchiveDir
	}
	if file.ArchiveBeforeDelete != nil {
		config.ArchiveBeforeDelete = *file.ArchiveBeforeDelete
	}
	if file.Quality != nil {
		if file.Quality.Store != nil {
			config.QualityStore = *file.Quality.Store
		}
		if file.Quality.OnReject != nil {
			config.QualityOnReject = *file.Quality.OnReject
		}
	}
	if file.Auth != nil {
		auth := file.Auth
		if auth.Enabled != nil {
			config.AuthEnabled = *auth.Enabled
		}
		if auth.Mode != nil {
			config.AuthMode = *auth.Mode
		}
		if auth.Token != nil {
			config.AuthToken = *auth.Token
		}
		if auth.TokenFile != nil {
			config.AuthTokenFile = *auth.TokenFile
		}
		if auth.Username != nil {
			config.AuthUsername = *auth.Username
		}
		if auth.Password != nil {
			config.AuthPassword = *auth.Password
		}
		if auth.PasswordHash != nil {
			config.AuthPasswordHash = *auth.PasswordHash
		}
		if auth.BootstrapUsername != nil {
			config.AuthBootstrapUser = *auth.BootstrapUsername
		}
		if auth.BootstrapPassword != nil {
			config.AuthBootstrapPass = *auth.BootstrapPassword
		}
		if auth.Write != nil {
			config.AuthWriteScope = *auth.Write
		}
		if auth.Query != nil {
			config.AuthQueryScope = *auth.Query
		}
		if auth.UsersFile != nil {
			config.AuthUsersFile = *auth.UsersFile
		}
		if auth.TokensFile != nil {
			config.AuthTokensFile = *auth.TokensFile
		}
	}
	if file.Admin != nil {
		if file.Admin.Enabled != nil {
			config.AdminEnabled = *file.Admin.Enabled
		}
		if file.Admin.StaticDir != nil {
			config.AdminStaticDir = *file.Admin.StaticDir
		}
		if file.Admin.ExposePaths != nil {
			config.AdminExposePaths = *file.Admin.ExposePaths
		}
	}
	if file.Cors != nil && file.Cors.AllowedOrigins != nil {
		config.CorsAllowedOrigins = *file.Cors.AllowedOrigins
	}
	if file.Monitor != nil {
		if file.Monitor.DiskPath != nil {
			config.MonitorDiskPath = *file.Monitor.DiskPath
		}
		if file.Monitor.DiskWarnPercent != nil {
			config.MonitorDiskWarnPercent = *file.Monitor.DiskWarnPercent
		}
		if file.Monitor.DiskCriticalPct != nil {
			config.MonitorDiskCriticalPct = *file.Monitor.DiskCriticalPct
		}
	}
	if file.Rollup != nil {
		if file.Rollup.Enabled != nil {
			config.RollupEnabled = *file.Rollup.Enabled
		}
		if file.Rollup.TargetDatabase != nil {
			config.RollupTargetDatabase = *file.Rollup.TargetDatabase
		}
		if file.Rollup.SourceDatabases != nil {
			config.RollupSourceDatabases = append([]string(nil), (*file.Rollup.SourceDatabases)...)
		}
		if file.Rollup.WindowMs != nil {
			config.RollupWindowMs = *file.Rollup.WindowMs
		}
		if file.Rollup.IntervalMs != nil {
			config.RollupIntervalMs = *file.Rollup.IntervalMs
		}
		if file.Rollup.LookbackWindows != nil {
			config.RollupLookbackWindows = *file.Rollup.LookbackWindows
		}
		if file.Rollup.Aggregate != nil {
			config.RollupAggregate = *file.Rollup.Aggregate
		}
	}
	if file.Compat != nil && file.Compat.Influx != nil {
		influx := file.Compat.Influx
		if influx.Enabled != nil {
			config.CompatInfluxEnabled = *influx.Enabled
		}
		if influx.MetricPrefix != nil {
			config.CompatInfluxMetricPrefix = *influx.MetricPrefix
		}
		if influx.TagFolding != nil {
			config.CompatInfluxTagFolding = *influx.TagFolding
		}
		if influx.FieldFolding != nil {
			config.CompatInfluxFieldFolding = *influx.FieldFolding
		}
		if influx.DuplicatePolicy != nil {
			config.CompatInfluxDuplicatePolicy = *influx.DuplicatePolicy
		}
		if influx.MaxBodyBytes != nil {
			config.CompatInfluxMaxBodyBytes = *influx.MaxBodyBytes
		}
		if influx.DefaultOrg != nil {
			config.CompatInfluxDefaultOrg = *influx.DefaultOrg
		}
		if influx.AllowQueryCredentials != nil {
			config.CompatInfluxAllowQueryCredentials = *influx.AllowQueryCredentials
		}
		if influx.RejectNoSync != nil {
			config.CompatInfluxRejectNoSync = *influx.RejectNoSync
		}
		if influx.InfluxQL != nil {
			config.CompatInfluxInfluxQL = *influx.InfluxQL
		}
		if influx.VersionHeader != nil {
			config.CompatInfluxVersionHeader = *influx.VersionHeader
		}
		if influx.CardinalityWarn != nil {
			config.CompatInfluxCardinalityWarn = *influx.CardinalityWarn
		}
	}
	if file.Write != nil {
		write := file.Write
		if write.WALDisabled != nil {
			config.WALDisabled = !*write.WALDisabled
		}
		if write.ReceivedTime != nil {
			config.WriteReceivedTime = *write.ReceivedTime
		}
		if write.FormatVersion != nil {
			config.WriteFormatVersion = normalizeFormatVersion(*write.FormatVersion)
		}
		if write.FsyncPolicy != nil {
			config.FsyncPolicy = *write.FsyncPolicy
		}
		if write.BlockTargetPoints != nil {
			config.BlockTargetPoints = *write.BlockTargetPoints
		}
		if write.BlockMinPoints != nil {
			config.BlockMinPoints = *write.BlockMinPoints
		}
		if write.FlushIntervalMs != nil {
			config.FlushIntervalMs = *write.FlushIntervalMs
		}
		if write.MaxBufferBytes != nil {
			config.MaxBufferBytes = *write.MaxBufferBytes
		}
		if write.MaxPendingPoints != nil {
			config.MaxPendingPoints = *write.MaxPendingPoints
		}
		if write.MaxBatch != nil {
			config.WriteMaxBatch = *write.MaxBatch
		}
		if write.MinFreeBytes != nil {
			config.WriteMinFreeBytes = *write.MinFreeBytes
		}
	}
	if file.Storage != nil && file.Storage.Segment != nil {
		if file.Storage.Segment.MaxBytes != nil {
			config.SegmentMaxBytes = *file.Storage.Segment.MaxBytes
		}
		if file.Storage.Segment.MaxPerDay != nil {
			config.SegmentMaxPerDay = *file.Storage.Segment.MaxPerDay
		}
	}
	if file.Cache != nil {
		if file.Cache.Blocks != nil {
			config.CacheBlocks = *file.Cache.Blocks
		}
		if file.Cache.FdGroups != nil {
			config.CacheFdGroups = *file.Cache.FdGroups
		}
	}
	if file.Query != nil && file.Query.DefaultLimit != nil {
		config.QueryDefaultLimit = *file.Query.DefaultLimit
	}
	if file.HTTP != nil && file.HTTP.MaxBodyBytes != nil {
		config.HTTPMaxBodyBytes = *file.HTTP.MaxBodyBytes
	}
	if file.Log != nil && file.Log.Level != nil {
		config.LogLevel = *file.Log.Level
	}
	return nil
}

// normalize fills derived defaults and clamps numeric values.
func (c *Config) normalize(explicitConfig bool) {
	if c.ArchiveDir == "" {
		c.ArchiveDir = filepath.Join(c.DataDir, "archive")
	}
	clampInt := func(name string, value *int) {
		rangeLimits := clamps[name]
		if int64(*value) < rangeLimits.min {
			*value = int(rangeLimits.min)
		} else if int64(*value) > rangeLimits.max {
			*value = int(rangeLimits.max)
		}
	}
	clampInt64 := func(name string, value *int64) {
		rangeLimits := clamps[name]
		if *value < rangeLimits.min {
			*value = rangeLimits.min
		} else if *value > rangeLimits.max {
			*value = rangeLimits.max
		}
	}
	clampInt("retentionDays", &c.RetentionDays)
	clampInt("blockTargetPoints", &c.BlockTargetPoints)
	clampInt("blockMinPoints", &c.BlockMinPoints)
	clampInt("flushIntervalMs", &c.FlushIntervalMs)
	clampInt64("maxBufferBytes", &c.MaxBufferBytes)
	clampInt("maxPendingPoints", &c.MaxPendingPoints)
	clampInt("cacheBlocks", &c.CacheBlocks)
	clampInt("cacheFdGroups", &c.CacheFdGroups)
	clampInt("segmentMaxPerDay", &c.SegmentMaxPerDay)
	clampInt64("segmentMaxBytes", &c.SegmentMaxBytes)
	clampInt64("maxBodyBytes", &c.HTTPMaxBodyBytes)
	clampInt("maxBatch", &c.WriteMaxBatch)
	clampInt64("cardinalityWarn", &c.CompatInfluxCardinalityWarn)
	clampInt("defaultLimit", &c.QueryDefaultLimit)
	clampInt64("compatMaxBodyBytes", &c.CompatInfluxMaxBodyBytes)
	clampInt("monitorDiskWarn", &c.MonitorDiskWarnPercent)
	clampInt("monitorDiskCritical", &c.MonitorDiskCriticalPct)
	clampInt64("minFreeBytes", &c.WriteMinFreeBytes)
	clampInt("rollupWindowMs", &c.RollupWindowMs)
	clampInt("rollupIntervalMs", &c.RollupIntervalMs)
	clampInt("rollupLookback", &c.RollupLookbackWindows)
	if !validDatabaseName(c.RollupTargetDatabase) {
		c.RollupTargetDatabase = defaults.RollupTargetDatabase
	}
	sources := make([]string, 0, len(c.RollupSourceDatabases))
	seenSources := make(map[string]struct{}, len(c.RollupSourceDatabases))
	for _, candidate := range c.RollupSourceDatabases {
		if !validDatabaseName(candidate) || candidate == c.RollupTargetDatabase {
			continue
		}
		if _, exists := seenSources[candidate]; exists {
			continue
		}
		seenSources[candidate] = struct{}{}
		sources = append(sources, candidate)
	}
	c.RollupSourceDatabases = sources
	switch c.RollupAggregate {
	case "avg", "sum", "min", "max", "count", "last":
	default:
		c.RollupAggregate = defaults.RollupAggregate
	}
}

// validDatabaseName mirrors the database name rule (^[a-zA-Z][a-zA-Z0-9_]{0,62}$).
func validDatabaseName(name string) bool {
	if len(name) < 1 || len(name) > 63 {
		return false
	}
	for index := 0; index < len(name); index++ {
		character := name[index]
		isLetter := (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z')
		isDigit := character >= '0' && character <= '9'
		if index == 0 {
			if !isLetter {
				return false
			}
			continue
		}
		if !isLetter && !isDigit && character != '_' {
			return false
		}
	}
	return true
}

// validate rejects unknown enum values and conflicting options (CFG-12).
func (c *Config) validate() error {
	enum := func(name string, value string, allowed ...string) error {
		for _, candidate := range allowed {
			if value == candidate {
				return nil
			}
		}
		return rtdberrors.New(rtdberrors.CodeInternal, "config: unknown %s %q (want one of %s)",
			name, value, strings.Join(allowed, ", "))
	}
	if err := enum("quality.store", c.QualityStore, "all", "good-uncertain", "good"); err != nil {
		return err
	}
	if err := enum("quality.onReject", c.QualityOnReject, "reject", "drop"); err != nil {
		return err
	}
	if err := enum("auth.mode", c.AuthMode, "token", "basic", "both"); err != nil {
		return err
	}
	if err := enum("fsyncPolicy", c.FsyncPolicy, "wal", "none"); err != nil {
		return err
	}
	if err := enum("compat.influx.tagFolding", c.CompatInfluxTagFolding, "metric", "ignore"); err != nil {
		return err
	}
	if err := enum("compat.influx.fieldFolding", c.CompatInfluxFieldFolding, "metric", "reject"); err != nil {
		return err
	}
	if err := enum("compat.influx.duplicatePolicy", c.CompatInfluxDuplicatePolicy, "last", "first"); err != nil {
		return err
	}
	if err := enum("compat.influx.influxql", c.CompatInfluxInfluxQL, "read-only", "off"); err != nil {
		return err
	}
	if err := enum("log.level", c.LogLevel, "debug", "info", "warn", "error"); err != nil {
		return err
	}
	if c.DataDir == "" {
		return rtdberrors.New(rtdberrors.CodeInternal, "config: dataDir must not be empty")
	}
	// Non-loopback listeners require authentication (E_AUTH at startup otherwise).
	if !c.AuthEnabled && !isLoopbackHost(c.Host) {
		return rtdberrors.New(rtdberrors.CodeAuth,
			"config: auth.enabled=false is only allowed on a loopback host, host=%q", c.Host)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	switch host {
	case "", "0.0.0.0", "::":
		return false
	}
	if strings.HasPrefix(host, "127.") || strings.EqualFold(host, "localhost") || host == "[::1]" || host == "::1" {
		return true
	}
	return false
}

// normalizeFormatVersion coerces write.formatVersion the same way as the Node config: only 1 selects
// format v1, any other value falls back to the default v2 (out-of-range values do not fail startup).
func normalizeFormatVersion(value int) int {
	if value == 1 {
		return 1
	}
	return 2
}

// environment overlays (schema env names; unset variables keep the current value).
func applyEnvironment(config *Config) {
	envStr := func(name string, target *string) {
		if value, ok := os.LookupEnv(name); ok && value != "" {
			*target = value
		}
	}
	envBool := func(name string, target *bool) {
		if value, ok := os.LookupEnv(name); ok {
			parsed, err := strconv.ParseBool(value)
			if err == nil {
				*target = parsed
			}
		}
	}
	envInt := func(name string, target *int) {
		if value, ok := os.LookupEnv(name); ok {
			parsed, err := strconv.Atoi(value)
			if err == nil {
				*target = parsed
			}
		}
	}
	envInt64 := func(name string, target *int64) {
		if value, ok := os.LookupEnv(name); ok {
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err == nil {
				*target = parsed
			}
		}
	}
	envStr("RTDB_DATA_DIR", &config.DataDir)
	envInt("RTDB_PORT", &config.Port)
	envStr("RTDB_HOST", &config.Host)
	envInt("RTDB_RETENTION_DAYS", &config.RetentionDays)
	envStr("RTDB_QUALITY_STORE", &config.QualityStore)
	envStr("RTDB_QUALITY_ON_REJECT", &config.QualityOnReject)
	envBool("RTDB_AUTH_ENABLED", &config.AuthEnabled)
	envStr("RTDB_AUTH_USERNAME", &config.AuthUsername)
	envStr("RTDB_AUTH_PASSWORD", &config.AuthPassword)
	envStr("RTDB_AUTH_USERS_FILE", &config.AuthUsersFile)
	envStr("RTDB_AUTH_TOKENS_FILE", &config.AuthTokensFile)
	envStr("RTDB_AUTH_BOOTSTRAP_USERNAME", &config.AuthBootstrapUser)
	envStr("RTDB_AUTH_BOOTSTRAP_PASSWORD", &config.AuthBootstrapPass)
	envBool("RTDB_ADMIN_ENABLED", &config.AdminEnabled)
	envBool("RTDB_ADMIN_EXPOSE_PATHS", &config.AdminExposePaths)
	envStr("RTDB_COMPAT_INFLUX_METRIC_PREFIX", &config.CompatInfluxMetricPrefix)
	envStr("RTDB_COMPAT_INFLUX_TAG_FOLDING", &config.CompatInfluxTagFolding)
	envStr("RTDB_COMPAT_INFLUX_FIELD_FOLDING", &config.CompatInfluxFieldFolding)
	envStr("RTDB_COMPAT_INFLUX_DUPLICATE_POLICY", &config.CompatInfluxDuplicatePolicy)
	envInt64("RTDB_COMPAT_INFLUX_MAX_BODY_BYTES", &config.CompatInfluxMaxBodyBytes)
	envStr("RTDB_COMPAT_INFLUX_DEFAULT_ORG", &config.CompatInfluxDefaultOrg)
	envBool("RTDB_COMPAT_INFLUX_ALLOW_QUERY_CREDENTIALS", &config.CompatInfluxAllowQueryCredentials)
	envBool("RTDB_COMPAT_INFLUX_REJECT_NO_SYNC", &config.CompatInfluxRejectNoSync)
	envStr("RTDB_COMPAT_INFLUX_INFLUXQL", &config.CompatInfluxInfluxQL)
	envStr("RTDB_COMPAT_INFLUX_VERSION_HEADER", &config.CompatInfluxVersionHeader)
	envInt64("RTDB_COMPAT_INFLUX_CARDINALITY_WARN_THRESHOLD", &config.CompatInfluxCardinalityWarn)
	// RTDB_WRITE_WAL_ENABLED is positive-sense; Config stores the inverted WALDisabled.
	if value, ok := os.LookupEnv("RTDB_WRITE_WAL_ENABLED"); ok {
		if parsed, err := strconv.ParseBool(value); err == nil {
			config.WALDisabled = !parsed
		}
	}
	envBool("RTDB_WRITE_RECEIVED_TIME", &config.WriteReceivedTime)
	envInt("RTDB_WRITE_FORMAT_VERSION", &config.WriteFormatVersion)
	config.WriteFormatVersion = normalizeFormatVersion(config.WriteFormatVersion)
	envBool("RTDB_ROLLUP_ENABLED", &config.RollupEnabled)
	envStr("RTDB_ROLLUP_TARGET_DATABASE", &config.RollupTargetDatabase)
	if sources, ok := os.LookupEnv("RTDB_ROLLUP_SOURCE_DATABASES"); ok && sources != "" {
		items := make([]string, 0)
		for _, item := range strings.Split(sources, ",") {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				items = append(items, trimmed)
			}
		}
		config.RollupSourceDatabases = items
	}
	envInt("RTDB_ROLLUP_WINDOW_MS", &config.RollupWindowMs)
	envInt("RTDB_ROLLUP_INTERVAL_MS", &config.RollupIntervalMs)
	envInt("RTDB_ROLLUP_LOOKBACK_WINDOWS", &config.RollupLookbackWindows)
	envStr("RTDB_ROLLUP_AGGREGATE", &config.RollupAggregate)
	envStr("RTDB_LOG_LEVEL", &config.LogLevel)
	envStr("RTDB_TOKEN", &config.AuthToken)
	if origins, ok := os.LookupEnv("RTDB_CORS_ALLOWED_ORIGINS"); ok && origins != "" {
		config.CorsAllowedOrigins = strings.Split(origins, ",")
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// String renders the config for logs.
func (c Config) String() string {
	return fmt.Sprintf("host=%s port=%d dataDir=%s auth=%s/%s compat.influx=%t log=%s",
		c.Host, c.Port, c.DataDir, c.AuthMode, boolLabel(c.AuthEnabled), c.CompatInfluxEnabled, c.LogLevel)
}

func boolLabel(value bool) string {
	if value {
		return "on"
	}
	return "off"
}
