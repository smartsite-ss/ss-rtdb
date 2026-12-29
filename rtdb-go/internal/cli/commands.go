// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// `rtdbctl` subcommand handlers (spec/cli/commands.md §4). Remote commands go through the Go SDK
// (demo/client-go); offline commands hit the local data root (local.go). Every handler returns an
// exit code: 0 success, 1 runtime failure; usage failures come back as *UsageError.

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"smartsite.top/ss-rtdb/demo/client-go"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/retention"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/auth"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/config"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/server"
)

// Environment carries everything one subcommand needs.
type Environment struct {
	Args      *ParsedArgs
	Out       func(string)
	Err       func(string)
	JSON      bool
	Config    config.Config
	DataDir   string
	BaseURL   string
	Token     string
	Timeout   int // 0 = client default
	Stdin     io.Reader
	ctx       context.Context
	apiClient *client.Client
}

// Context is the request scope of this invocation.
func (e *Environment) Context() context.Context {
	if e.ctx == nil {
		return context.Background()
	}
	return e.ctx
}

// API returns the lazily constructed remote client.
func (e *Environment) API() (*client.Client, error) {
	if e.apiClient == nil {
		options := client.Options{BaseURL: e.BaseURL, Token: e.Token}
		if e.Timeout > 0 {
			options.TimeoutMs = e.Timeout
		}
		built, err := client.New(options)
		if err != nil {
			return nil, err
		}
		e.apiClient = built
	}
	return e.apiClient, nil
}

// Handler runs one subcommand and returns its exit code.
type Handler func(*Environment) (int, error)

// Handlers is the subcommand registry.
var Handlers = map[string]Handler{
	"serve":     serveCommand,
	"status":    statusCommand,
	"metrics":   metricsCommand,
	"backup":    backupCommand,
	"restore":   restoreCommand,
	"archive":   archiveCommand,
	"metadata":  metadataCommand,
	"retention": retentionCommand,
	"size":      sizeCommand,
	"diagnose":  diagnoseCommand,
	"alias":     aliasCommand,
	"compact":   compactCommand,
	"reblock":   reblockCommand,
	"repair":    repairCommand,
	"user":      userCommand,
	"token":     tokenCommand,
}

// requireRole validates an admin/write/readonly role value.
func requireRole(value string) (string, error) {
	switch value {
	case "admin", "write", "readonly":
		return value, nil
	}
	return "", usageError("--role must be admin | write | readonly: %s", value)
}

// requireFlagString returns a required option value.
func requireFlagString(args *ParsedArgs, name string) (string, error) {
	value := args.FlagString(name)
	if value == "" {
		return "", usageError("missing required option: --%s", name)
	}
	return value, nil
}

// requireDate parses a mandatory `yyyyMMdd` positional/option value.
func requireDate(value string, label string) (uint32, error) {
	dateNumber, ok := retention.ParseDateFolderName(value)
	if !ok {
		return 0, usageError("%s must use the yyyyMMdd form: %s", label, value)
	}
	return dateNumber, nil
}

// listenOn opens the TCP listener for `serve`.
func listenOn(address string) (net.Listener, error) {
	return net.Listen("tcp", address)
}

/* ---------- serve ---------- */

// ensureBootstrapAdmin mirrors the Node runtime (`ensureBootstrapAdmin` in server.ts): when
// authentication is enabled and the user store is still empty, create the configured bootstrap
// administrator. It returns the created user name, or "" when nothing was created.
func ensureBootstrapAdmin(cfg config.Config, users *auth.UserStore) (string, error) {
	if !cfg.AuthEnabled || users.Count() > 0 {
		return "", nil
	}
	username := strings.TrimSpace(cfg.AuthBootstrapUser)
	password := cfg.AuthBootstrapPass
	if username == "" || password == "" {
		return "", nil
	}
	if _, err := users.Create(auth.CreateUserInput{Username: username, Password: password, Role: auth.RoleAdmin}); err != nil {
		return "", err
	}
	return username, nil
}

// resolveAuthStorePath mirrors the Node runtime: an empty auth.usersFile / auth.tokensFile means
// `<dataDir>/<defaultName>` (config.ts documents both fields as "empty = dataDir/...").
func resolveAuthStorePath(configured string, dataDir string, defaultName string) string {
	if configured != "" {
		return configured
	}
	return filepath.Join(dataDir, defaultName)
}

func serveCommand(environment *Environment) (int, error) {
	cfg := environment.Config
	ctx, cancel := context.WithCancel(environment.Context())
	defer cancel()
	engineOptions := rtdbcore.DefaultOptions(cfg.DataDir)
	engineOptions.RetentionDays = cfg.RetentionDays
	engineOptions.ArchiveBeforeDelete = cfg.ArchiveBeforeDelete
	engineOptions.ArchiveDir = cfg.ArchiveDir
	engineOptions.SegmentMaxBytes = cfg.SegmentMaxBytes
	engineOptions.SegmentMaxPerDay = cfg.SegmentMaxPerDay
	engineOptions.BlockTargetPoints = cfg.BlockTargetPoints
	engineOptions.BlockMinPoints = cfg.BlockMinPoints
	engineOptions.FlushIntervalMs = cfg.FlushIntervalMs
	engineOptions.MaxBufferBytes = cfg.MaxBufferBytes
	engineOptions.MaxPendingPoints = cfg.MaxPendingPoints
	engineOptions.CacheBlocks = cfg.CacheBlocks
	engineOptions.CacheFdGroups = cfg.CacheFdGroups
	engineOptions.WALDisabled = cfg.WALDisabled
	receivedTime := cfg.WriteReceivedTime
	engineOptions.ReceivedTime = &receivedTime
	engineOptions.FormatVersion = uint16(cfg.WriteFormatVersion)
	engineOptions.FsyncPolicy = rtdbcore.FsyncPolicy(cfg.FsyncPolicy)
	engineOptions.QualityStore = rtdbcore.QualityStorePolicy(cfg.QualityStore)
	engineOptions.QualityOnReject = rtdbcore.QualityOnReject(cfg.QualityOnReject)
	engineOptions.MinFreeBytes = cfg.WriteMinFreeBytes
	engineOptions.Rollup = rtdbcore.RollupOptions{
		Enabled:         cfg.RollupEnabled,
		TargetDatabase:  cfg.RollupTargetDatabase,
		SourceDatabases: append([]string(nil), cfg.RollupSourceDatabases...),
		WindowMs:        cfg.RollupWindowMs,
		IntervalMs:      cfg.RollupIntervalMs,
		LookbackWindows: cfg.RollupLookbackWindows,
		Aggregate:       rtdbcore.RollupAggregate(cfg.RollupAggregate),
	}
	engine, err := rtdbcore.Open(ctx, engineOptions)
	if err != nil {
		return 1, err
	}
	users := auth.NewUserStore(resolveAuthStorePath(cfg.AuthUsersFile, cfg.DataDir, "rtdb-users.json"))
	if err := users.Load(); err != nil {
		_ = engine.Close(ctx)
		return 1, err
	}
	createdAdmin, bootstrapErr := ensureBootstrapAdmin(cfg, users)
	if bootstrapErr != nil {
		_ = engine.Close(ctx)
		return 1, bootstrapErr
	}
	if createdAdmin != "" {
		environment.Out(fmt.Sprintf("rtdbctl serve: created the bootstrap administrator %q (change its password after signing in)", createdAdmin))
	}
	tokens := auth.NewTokenStore(resolveAuthStorePath(cfg.AuthTokensFile, cfg.DataDir, "rtdb-tokens.json"))
	if err := tokens.Load(); err != nil {
		_ = engine.Close(ctx)
		return 1, err
	}
	instance := server.New(cfg, engine, users, tokens, cfg.AdminStaticDir)
	listenAddress := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	listener, listenErr := listenOn(listenAddress)
	if listenErr != nil {
		_ = engine.Close(ctx)
		return 1, listenErr
	}
	environment.Out(fmt.Sprintf("rtdbctl serve: listening on http://%s (dataDir=%s)",
		listener.Addr().String(), cfg.DataDir))
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-signals
		environment.Out("rtdbctl serve: shutting down...")
		cancel()
		_ = listener.Close()
	}()
	serveError := http.Serve(listener, instance.Handler())
	shutdownFailure := engine.Close(ctx)
	if !isServeShutdownError(serveError) {
		return 1, serveError
	}
	if shutdownFailure != nil {
		return 1, shutdownFailure
	}
	return 0, nil
}

// isServeShutdownError treats the normal signal-triggered listener close as a clean exit.
// Closing the listener makes http.Serve return a wrapped net.ErrClosed, not http.ErrServerClosed.
func isServeShutdownError(err error) bool {
	return err == nil || err == http.ErrServerClosed || errors.Is(err, net.ErrClosed)
}

/* ---------- status ---------- */

func statusCommand(environment *Environment) (int, error) {
	api, err := environment.API()
	if err != nil {
		return 1, err
	}
	if environment.JSON {
		// Field-identical passthrough of the HTTP response body (spec/cli/commands.md §5).
		raw, err := api.StatusRaw(environment.Context())
		if err != nil {
			return 1, err
		}
		emitJSON(environment.Out, raw)
		return 0, nil
	}
	report, err := api.Status(environment.Context())
	if err != nil {
		return 1, err
	}
	lines := [][2]string{
		{"uptimeMs", formatNumber(report.UptimeMs)},
		{"databases", strconv.Itoa(report.Databases)},
		{"metrics", strconv.Itoa(report.Metrics)},
		{"cpu.percent", fmt.Sprintf("%s %%", strconv.FormatFloat(report.Cpu.Percent, 'f', -1, 64))},
		{"cpu.systemPercent", fmt.Sprintf("%s %%", strconv.FormatFloat(report.Cpu.SystemPercent, 'f', -1, 64))},
		{"memory.rssMb", fmt.Sprintf("%s MiB", strconv.FormatFloat(report.Memory.RssMb, 'f', -1, 64))},
		{"memory.systemPercent", fmt.Sprintf("%s %%", strconv.FormatFloat(report.Memory.SystemPercent, 'f', -1, 64))},
		{"memory.heapPercent", fmt.Sprintf("%s %%", strconv.FormatFloat(report.Memory.HeapPercent, 'f', -1, 64))},
		{"write.pointsPerSec", fmt.Sprintf("%v", report.Write.PointsPerSec)},
		{"write.buffered", formatNumber(report.Write.Buffered)},
		{"write.duplicates", formatNumber(report.Write.Duplicates)},
		{"write.backfilled", formatNumber(report.Write.Backfilled)},
		{"write.qualityDropped", formatNumber(report.Write.QualityDropped)},
		{"write.tagsIgnored", formatNumber(report.Write.TagsIgnored)},
		{"wal.pendingBytes", formatBytes(report.Wal.PendingBytes)},
		{"wal.outstandingBatches", strconv.FormatInt(report.Wal.OutstandingBatches, 10)},
		{"segments.openFiles", strconv.FormatInt(report.Segments.OpenFiles, 10)},
		{"cache.blocks", strconv.FormatInt(report.Cache.Blocks, 10)},
	}
	if report.Disk != nil {
		lines = append(lines,
			[2]string{"disk.path", report.Disk.Path},
			[2]string{"disk.usedPercent", fmt.Sprintf("%v %%", report.Disk.UsedPercent)},
			[2]string{"disk.state", report.Disk.State},
		)
	} else {
		lines = append(lines,
			[2]string{"disk.path", "-"},
			[2]string{"disk.usedPercent", "-"},
			[2]string{"disk.state", "-"},
		)
	}
	printRecord(environment.Out, false, lines, report)
	return 0, nil
}

/* ---------- metrics ---------- */

func metricsCommand(environment *Environment) (int, error) {
	database, err := environment.Args.RequirePositional(0, "database")
	if err != nil {
		return 0, err
	}
	prefix := environment.Args.FlagString("prefix")
	api, err := environment.API()
	if err != nil {
		return 1, err
	}
	metrics, err := api.ListMetrics(environment.Context(), database)
	if err != nil {
		return 1, err
	}
	filtered := make([]client.MetricSummary, 0, len(metrics))
	for _, metric := range metrics {
		if prefix == "" || strings.HasPrefix(metric.MetricName, prefix) {
			filtered = append(filtered, metric)
		}
	}
	if environment.JSON {
		emitJSON(environment.Out, map[string]any{"database": database, "metrics": filteredJSON(filtered)})
		return 0, nil
	}
	if len(filtered) == 0 {
		if prefix == "" {
			environment.Out(fmt.Sprintf("no metrics under database %s", database))
		} else {
			environment.Out(fmt.Sprintf("no metrics under database %s matching prefix %q", database, prefix))
		}
		return 0, nil
	}
	rows := make([][]string, 0, len(filtered))
	for _, metric := range filtered {
		rows = append(rows, []string{
			metric.MetricName,
			formatTimestamp(metric.FirstTs),
			formatTimestamp(metric.LastTs),
		})
	}
	for _, line := range renderTable([]string{"Metric", "First", "Last"}, rows) {
		environment.Out(line)
	}
	environment.Out(fmt.Sprintf("%d metric(s)", len(filtered)))
	return 0, nil
}

// filteredJSON renders metric summaries in the wire shape (valueType numeric).
func filteredJSON(metrics []client.MetricSummary) []map[string]any {
	out := make([]map[string]any, 0, len(metrics))
	for _, metric := range metrics {
		entry := map[string]any{
			"metricName": metric.MetricName,
			"firstTs":    metric.FirstTs,
			"lastTs":     metric.LastTs,
		}
		if metric.ValueType != nil {
			entry["valueType"] = *metric.ValueType
		}
		out = append(out, entry)
	}
	return out
}

/* ---------- backup (HTTP) ---------- */

func backupCommand(environment *Environment) (int, error) {
	database, err := environment.Args.RequirePositional(0, "database")
	if err != nil {
		return 0, err
	}
	targetDirectory, err := environment.Args.RequirePositional(1, "directory")
	if err != nil {
		return 0, err
	}
	options := &client.BackupRangeOptions{
		StartDay: environment.Args.FlagString("from"),
		EndDay:   environment.Args.FlagString("to"),
	}
	if options.StartDay == "" && options.EndDay == "" {
		options = nil
	}
	api, err := environment.API()
	if err != nil {
		return 1, err
	}
	result, err := api.Backup(environment.Context(), database, targetDirectory, options)
	if err != nil {
		return 1, err
	}
	mode := "full"
	if result.Partial {
		mode = "range"
	}
	lines := [][2]string{
		{"database", result.Database},
		{"targetDirectory", result.TargetDirectory},
		{"mode", mode},
	}
	if result.Partial {
		rangeText := "days"
		if len(result.Days) > 0 {
			rangeText = fmt.Sprintf("%08d..%08d (%d day(s))", result.Days[0], result.Days[len(result.Days)-1], len(result.Days))
		}
		lines = append(lines, [2]string{"days", rangeText})
	}
	lines = append(lines,
		[2]string{"files", strconv.Itoa(result.Files)},
		[2]string{"totalBytes", formatBytes(result.TotalBytes)},
	)
	// Wire payload: {"database","targetDirectory","files","totalBytes","partial","range","days"}.
	jsonPayload := map[string]any{
		"database":        result.Database,
		"targetDirectory": result.TargetDirectory,
		"files":           result.Files,
		"totalBytes":      result.TotalBytes,
		"partial":         result.Partial,
		"range":           nil,
		"days":            nil,
	}
	if result.Range != nil {
		jsonPayload["range"] = map[string]any{
			"startDay":       result.Range.StartDay,
			"endDay":         result.Range.EndDay,
			"dayCount":       result.Range.DayCount,
			"startTimestamp": result.Range.StartTimestamp,
			"endTimestamp":   result.Range.EndTimestamp,
		}
		jsonPayload["days"] = result.Days
	}
	printRecord(environment.Out, environment.JSON, lines, jsonPayload)
	return 0, nil
}

/* ---------- restore (offline) ---------- */

func restoreCommand(environment *Environment) (int, error) {
	database, err := environment.Args.RequirePositional(0, "database")
	if err != nil {
		return 0, err
	}
	if archiveArgument := environment.Args.FlagString("archive"); archiveArgument != "" {
		dateNumber, err := requireDate(archiveArgument, "--archive")
		if err != nil {
			return 0, err
		}
		day, err := RestoreDatabaseDayFromArchive(environment.DataDir, database, dateNumber)
		if err != nil {
			return 1, err
		}
		lines := [][2]string{
			{"database", day.Database},
			{"date", day.DayLabel},
			{"sourceArchiveFilePath", day.SourceArchiveFilePath},
			{"targetDayDirectory", day.TargetDayDirectory},
			{"files", strconv.Itoa(day.FileCount)},
			{"totalBytes", formatBytes(day.TotalBytes)},
		}
		printRecord(environment.Out, environment.JSON, lines, day)
		return 0, nil
	}

	backupDirectory, err := environment.Args.RequirePositional(1, "directory")
	if err != nil {
		return 0, err
	}
	summary, err := RestoreDatabase(environment.Context(), environment.DataDir, database, backupDirectory)
	if err != nil {
		return 1, err
	}
	lines := [][2]string{
		{"database", summary.Database},
		{"sourceDirectory", summary.SourceDirectory},
		{"targetDirectory", summary.TargetDirectory},
		{"mode", summary.Mode},
	}
	if summary.Mode == "merge" {
		labels := make([]string, 0, len(summary.Days))
		for _, day := range summary.Days {
			labels = append(labels, retention.FormatDateFolderName(day))
		}
		lines = append(lines, [2]string{"days", strings.Join(labels, ", ")})
	}
	lines = append(lines,
		[2]string{"files", strconv.Itoa(summary.FileCount)},
		[2]string{"totalBytes", formatBytes(summary.TotalBytes)},
	)
	printRecord(environment.Out, environment.JSON, lines, summary)
	return 0, nil
}

/* ---------- archive (offline) ---------- */

func archiveCommand(environment *Environment) (int, error) {
	database, err := environment.Args.RequirePositional(0, "database")
	if err != nil {
		return 0, err
	}
	if len(environment.Args.Positionals) >= 2 {
		dateNumber, err := requireDate(environment.Args.Positionals[1], "date")
		if err != nil {
			return 0, err
		}
		summary, err := ArchiveDatabaseDay(environment.DataDir, database, dateNumber)
		if err != nil {
			return 1, err
		}
		lines := [][2]string{
			{"database", summary.Database},
			{"date", summary.DayLabel},
			{"archiveFilePath", summary.ArchiveFilePath},
			{"files", strconv.Itoa(summary.EntryCount)},
			{"totalBytes", formatBytes(summary.TotalBytes)},
		}
		printRecord(environment.Out, environment.JSON, lines, summary)
		return 0, nil
	}

	list, err := ListDatabaseArchives(environment.DataDir, database)
	if err != nil {
		return 1, err
	}
	if environment.JSON {
		emitJSON(environment.Out, list)
		return 0, nil
	}
	environment.Out(fmt.Sprintf("database: %s", list.Database))
	environment.Out(fmt.Sprintf("archiveDirectory: %s", list.ArchiveDirectory))
	if len(list.Archives) == 0 {
		environment.Out("no archives")
		return 0, nil
	}
	rows := make([][]string, 0, len(list.Archives))
	for _, archive := range list.Archives {
		rows = append(rows, []string{archive.DayLabel, formatBytes(archive.TotalBytes), archive.ArchiveFilePath})
	}
	for _, line := range renderTable([]string{"Day", "Size", "Archive"}, rows) {
		environment.Out(line)
	}
	environment.Out(fmt.Sprintf("%d archive(s)", len(list.Archives)))
	return 0, nil
}

/* ---------- metadata (offline) ---------- */

func metadataCommand(environment *Environment) (int, error) {
	subcommand, err := environment.Args.RequirePositional(0, "metadata subcommand")
	if err != nil {
		return 0, err
	}
	if subcommand != "rebuild" {
		return 0, usageError("unsupported metadata subcommand: %s (expected rebuild)", subcommand)
	}
	database, err := environment.Args.RequirePositional(1, "database")
	if err != nil {
		return 0, err
	}
	var startDay *uint32
	if value := environment.Args.FlagString("from"); value != "" {
		parsed, err := requireDate(value, "--from")
		if err != nil {
			return 0, err
		}
		startDay = &parsed
	}
	var endDay *uint32
	if value := environment.Args.FlagString("to"); value != "" {
		parsed, err := requireDate(value, "--to")
		if err != nil {
			return 0, err
		}
		endDay = &parsed
	}
	summary, err := RebuildDatabaseMetricMetadata(environment.Context(), environment.DataDir, database, startDay, endDay)
	if err != nil {
		return 1, err
	}
	startText := "(unbounded)"
	if summary.StartDay != nil {
		startText = strconv.FormatUint(uint64(*summary.StartDay), 10)
	}
	endText := "(unbounded)"
	if summary.EndDay != nil {
		endText = strconv.FormatUint(uint64(*summary.EndDay), 10)
	}
	daysText := "(none)"
	if len(summary.RebuiltDays) > 0 {
		labels := make([]string, 0, len(summary.RebuiltDays))
		for _, day := range summary.RebuiltDays {
			labels = append(labels, strconv.FormatUint(uint64(day), 10))
		}
		daysText = strings.Join(labels, ", ")
	}
	lines := [][2]string{
		{"database", summary.Database},
		{"startDay", startText},
		{"endDay", endText},
		{"rebuiltDays", daysText},
		{"metricCount", strconv.Itoa(summary.MetricCount)},
	}
	printRecord(environment.Out, environment.JSON, lines, summary)
	return 0, nil
}

/* ---------- retention ---------- */

func retentionCommand(environment *Environment) (int, error) {
	database, err := environment.Args.RequirePositional(0, "database")
	if err != nil {
		return 0, err
	}
	if len(environment.Args.Positionals) < 2 {
		days, ok, err := ReadRetentionDaysOffline(environment.DataDir, database)
		if err != nil {
			return 1, err
		}
		var retentionDays any
		retentionText := notSetLabel
		if ok {
			retentionDays = days
			retentionText = strconv.Itoa(days)
		}
		printRecord(environment.Out, environment.JSON, [][2]string{
			{"database", database},
			{"retentionDays", retentionText},
		}, map[string]any{"database": database, "retentionDays": retentionDays})
		return 0, nil
	}

	days, err := strconv.Atoi(environment.Args.Positionals[1])
	if err != nil || days < 0 {
		return 0, usageError("retention days must be a non-negative integer: %s", environment.Args.Positionals[1])
	}
	api, err := environment.API()
	if err != nil {
		return 1, err
	}
	if err := api.SetRetention(environment.Context(), database, days); err != nil {
		return 1, err
	}
	printRecord(environment.Out, environment.JSON, [][2]string{
		{"database", database},
		{"retentionDays", strconv.Itoa(days)},
		{"ok", "true"},
	}, map[string]any{"database": database, "retentionDays": days, "ok": true})
	return 0, nil
}

/* ---------- size (offline) ---------- */

func sizeCommand(environment *Environment) (int, error) {
	database, err := environment.Args.RequirePositional(0, "database")
	if err != nil {
		return 0, err
	}
	report, err := MeasureDatabaseSize(environment.DataDir, database)
	if err != nil {
		return 1, err
	}
	includeDays := environment.Args.FlagBool("by-day")
	var retentionDays any
	retentionText := notSetLabel
	if report.RetentionDays != nil {
		retentionDays = *report.RetentionDays
		retentionText = strconv.Itoa(*report.RetentionDays)
	}
	payload := map[string]any{
		"database":      report.Database,
		"directory":     report.Directory,
		"fileCount":     report.FileCount,
		"totalBytes":    report.TotalBytes,
		"retentionDays": retentionDays,
	}
	if includeDays {
		breakdown := map[string]int64{
			"segmentBytes": report.Breakdown.SegmentBytes,
			"indexBytes":   report.Breakdown.IndexBytes,
			"walBytes":     report.Breakdown.WALBytes,
			"otherBytes":   report.Breakdown.OtherBytes,
		}
		payload["breakdown"] = breakdown
		days := make([]map[string]any, 0, len(report.Days))
		for _, day := range report.Days {
			files := make([]map[string]any, 0, len(day.Files))
			for _, file := range day.Files {
				files = append(files, map[string]any{
					"name":  file.Name,
					"bytes": file.Bytes,
				})
			}
			days = append(days, map[string]any{
				"dateNumber": day.DateNumber,
				"dayLabel":   day.DayLabel,
				"fileCount":  day.FileCount,
				"totalBytes": day.TotalBytes,
				"files":      files,
			})
		}
		payload["days"] = days
	}
	if environment.JSON {
		emitJSON(environment.Out, payload)
		return 0, nil
	}
	environment.Out(fmt.Sprintf("database: %s", report.Database))
	environment.Out(fmt.Sprintf("directory: %s", report.Directory))
	environment.Out(fmt.Sprintf("files: %d", report.FileCount))
	environment.Out(fmt.Sprintf("size: %s (%s bytes)", formatBytes(report.TotalBytes), formatNumber(report.TotalBytes)))
	environment.Out(fmt.Sprintf("retentionDays: %s", retentionText))
	if includeDays && len(report.Days) > 0 {
		environment.Out("")
		rows := make([][]string, 0, len(report.Days))
		for _, day := range report.Days {
			rows = append(rows, []string{day.DayLabel, strconv.Itoa(day.FileCount), formatBytes(day.TotalBytes)})
		}
		for _, line := range renderTable([]string{"Day", "Files", "Size"}, rows) {
			environment.Out(line)
		}
	}
	return 0, nil
}

/* ---------- repair (offline) ---------- */

func repairCommand(environment *Environment) (int, error) {
	database, err := environment.Args.RequirePositional(0, "database")
	if err != nil {
		return 0, err
	}
	var dateNumber *uint32
	if len(environment.Args.Positionals) >= 2 {
		parsed, err := requireDate(environment.Args.Positionals[1], "date")
		if err != nil {
			return 0, err
		}
		dateNumber = &parsed
	}
	summary, err := RepairDatabase(environment.DataDir, database, dateNumber, environment.Args.FlagBool("recover-wal"))
	if err != nil {
		return 1, err
	}
	dateText := "(whole database)"
	if dateNumber != nil {
		dateText = retention.FormatDateFolderName(*dateNumber)
	}
	lines := [][2]string{
		{"database", summary.Database},
		{"date", dateText},
		{"segments", strconv.Itoa(summary.SegmentCount)},
		{"truncatedSegments", strconv.Itoa(summary.TruncatedSegmentCount)},
		{"truncatedBytes", formatBytes(summary.TruncatedBytes)},
		{"rebuiltIndexes", strconv.Itoa(summary.RebuiltIndexCount)},
		{"replayedWalEntries", strconv.Itoa(summary.ReplayedEntryCount)},
		{"discardedWalTailBytes", formatBytes(summary.DiscardedWalTailBytes)},
		{"recoveredWalEntries", strconv.Itoa(summary.RecoveredWalEntries)},
		{"discardedCorruptWalBytes", formatBytes(summary.DiscardedCorruptWalBytes)},
	}
	printRecord(environment.Out, environment.JSON, lines, summary)
	return 0, nil
}

/* ---------- user ---------- */

func userCommand(environment *Environment) (int, error) {
	subcommand, err := environment.Args.RequirePositional(0, "user subcommand")
	if err != nil {
		return 0, err
	}
	switch subcommand {
	case "add":
		return userAddCommand(environment)
	case "list":
		return userListCommand(environment)
	case "remove":
		return userRemoveCommand(environment)
	case "passwd":
		return userPasswdCommand(environment)
	}
	return 0, usageError("unsupported user subcommand: %s (expected add|list|remove|passwd)", subcommand)
}

func userAddCommand(environment *Environment) (int, error) {
	username, err := environment.Args.RequirePositional(1, "user name")
	if err != nil {
		return 0, err
	}
	password, err := requireFlagString(environment.Args, "password")
	if err != nil {
		return 0, err
	}
	role := "write"
	if value := environment.Args.FlagString("role"); value != "" {
		if role, err = requireRole(value); err != nil {
			return 0, err
		}
	}
	enabled := !environment.Args.FlagBool("disabled")
	api, err := environment.API()
	if err != nil {
		return 1, err
	}
	user, err := api.CreateUser(environment.Context(), client.CreateUserRequest{
		Username: username, Password: password, Role: role, Enabled: &enabled,
	})
	if err != nil {
		return 1, err
	}
	printRecord(environment.Out, environment.JSON, userLines(user), userJSON(user))
	return 0, nil
}

func userListCommand(environment *Environment) (int, error) {
	api, err := environment.API()
	if err != nil {
		return 1, err
	}
	users, err := api.ListUsers(environment.Context())
	if err != nil {
		return 1, err
	}
	if environment.JSON {
		emitJSON(environment.Out, map[string]any{"users": usersJSON(users)})
		return 0, nil
	}
	if len(users) == 0 {
		environment.Out("no users")
		return 0, nil
	}
	rows := make([][]string, 0, len(users))
	for _, user := range users {
		state := "disabled"
		if user.Enabled {
			state = "enabled"
		}
		rows = append(rows, []string{user.Username, user.Role, state, formatTimestamp(user.CreatedAt)})
	}
	for _, line := range renderTable([]string{"User", "Role", "State", "Created"}, rows) {
		environment.Out(line)
	}
	environment.Out(fmt.Sprintf("%d user(s)", len(users)))
	return 0, nil
}

func userRemoveCommand(environment *Environment) (int, error) {
	username, err := environment.Args.RequirePositional(1, "user name")
	if err != nil {
		return 0, err
	}
	api, err := environment.API()
	if err != nil {
		return 1, err
	}
	if err := api.RemoveUser(environment.Context(), username); err != nil {
		return 1, err
	}
	printRecord(environment.Out, environment.JSON, [][2]string{
		{"user", username}, {"ok", "true"},
	}, map[string]any{"user": username, "ok": true})
	return 0, nil
}

func userPasswdCommand(environment *Environment) (int, error) {
	username, err := environment.Args.RequirePositional(1, "user name")
	if err != nil {
		return 0, err
	}
	password, err := requireFlagString(environment.Args, "password")
	if err != nil {
		return 0, err
	}
	api, err := environment.API()
	if err != nil {
		return 1, err
	}
	user, err := api.UpdateUser(environment.Context(), username, client.UpdateUserRequest{Password: password, HasPassword: true})
	if err != nil {
		return 1, err
	}
	printRecord(environment.Out, environment.JSON, userLines(user), userJSON(user))
	return 0, nil
}

func userLines(user client.UserInfo) [][2]string {
	state := "disabled"
	if user.Enabled {
		state = "enabled"
	}
	return [][2]string{
		{"user", user.Username},
		{"role", user.Role},
		{"state", state},
		{"createdAt", formatTimestamp(user.CreatedAt)},
		{"updatedAt", formatTimestamp(user.UpdatedAt)},
	}
}

func userJSON(user client.UserInfo) map[string]any {
	return map[string]any{
		"username":  user.Username,
		"role":      user.Role,
		"enabled":   user.Enabled,
		"createdAt": user.CreatedAt,
		"updatedAt": user.UpdatedAt,
	}
}

func usersJSON(users []client.UserInfo) []map[string]any {
	out := make([]map[string]any, 0, len(users))
	for _, user := range users {
		out = append(out, userJSON(user))
	}
	return out
}

/* ---------- token ---------- */

func tokenCommand(environment *Environment) (int, error) {
	subcommand, err := environment.Args.RequirePositional(0, "token subcommand")
	if err != nil {
		return 0, err
	}
	switch subcommand {
	case "issue":
		return tokenIssueCommand(environment)
	case "list":
		return tokenListCommand(environment)
	case "revoke":
		return tokenRevokeCommand(environment)
	}
	return 0, usageError("unsupported token subcommand: %s (expected issue|list|revoke)", subcommand)
}

func tokenIssueCommand(environment *Environment) (int, error) {
	userName, err := environment.Args.RequirePositional(1, "user name")
	if err != nil {
		return 0, err
	}
	request := client.IssueTokenRequest{User: userName}
	if value := environment.Args.FlagString("role"); value != "" {
		request.Role, err = requireRole(value)
		if err != nil {
			return 0, err
		}
	}
	request.Label = environment.Args.FlagString("label")
	if value := environment.Args.FlagString("ttl"); value != "" {
		ttlMs, parseErr := strconv.ParseInt(value, 10, 64)
		if parseErr != nil || ttlMs <= 0 {
			return 0, usageError("--ttl must be a positive integer of milliseconds: %s", value)
		}
		request.TTLMs = ttlMs
		request.HasTTL = true
	}
	api, err := environment.API()
	if err != nil {
		return 1, err
	}
	issued, err := api.IssueToken(environment.Context(), request)
	if err != nil {
		return 1, err
	}
	expiresText := "(never)"
	if issued.TokenRecord.ExpiresAt != nil {
		expiresText = formatTimestamp(*issued.TokenRecord.ExpiresAt)
	}
	lines := [][2]string{
		{"token", issued.Token},
		{"tokenId", issued.TokenRecord.TokenID},
		{"user", issued.TokenRecord.User},
		{"role", issued.TokenRecord.Role},
		{"label", issued.TokenRecord.Label},
		{"expiresAt", expiresText},
	}
	printRecord(environment.Out, environment.JSON, lines, issued)
	return 0, nil
}

func tokenListCommand(environment *Environment) (int, error) {
	api, err := environment.API()
	if err != nil {
		return 1, err
	}
	tokens, err := api.ListTokens(environment.Context())
	if err != nil {
		return 1, err
	}
	if environment.JSON {
		emitJSON(environment.Out, map[string]any{"tokens": tokens})
		return 0, nil
	}
	if len(tokens) == 0 {
		environment.Out("no tokens")
		return 0, nil
	}
	nowMs := time.Now().UnixMilli()
	rows := make([][]string, 0, len(tokens))
	for _, token := range tokens {
		rows = append(rows, []string{
			token.TokenID, token.User, token.Role, token.Label,
			tokenState(token.RevokedAt, token.ExpiresAt, nowMs),
			formatTimestamp(token.CreatedAt),
		})
	}
	for _, line := range renderTable([]string{"Token", "User", "Role", "Label", "State", "Created"}, rows) {
		environment.Out(line)
	}
	environment.Out(fmt.Sprintf("%d token(s)", len(tokens)))
	return 0, nil
}

func tokenRevokeCommand(environment *Environment) (int, error) {
	tokenID, err := environment.Args.RequirePositional(1, "token id")
	if err != nil {
		return 0, err
	}
	api, err := environment.API()
	if err != nil {
		return 1, err
	}
	if err := api.RevokeToken(environment.Context(), tokenID); err != nil {
		return 1, err
	}
	printRecord(environment.Out, environment.JSON, [][2]string{
		{"tokenId", tokenID}, {"ok", "true"},
	}, map[string]any{"tokenId": tokenID, "ok": true})
	return 0, nil
}

func tokenState(revokedAt *int64, expiresAt *int64, nowMs int64) string {
	if revokedAt != nil {
		return "revoked"
	}
	if expiresAt != nil && *expiresAt <= nowMs {
		return "expired"
	}
	return "active"
}
