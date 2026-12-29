// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Public export surface of `@ss/rtdb-core` (Detailed Design §2.1 / §2.4)
 *
 * Constraint: this package has zero runtime dependencies; public types and encoder primitives are
 *       exposed uniformly from here, and both Form A (library integration) and Form B
 *       (rtdb-server) depend only on this entry point.
 */

/* ---------- Types and configuration ---------- */
export {
  DEFAULT_RANGE_LIMIT,
  ENGINE_CLAMPS,
  ENGINE_DEFAULTS,
  VALUE_TYPE_NAME,
  ValueType,
  WRITE_LIMITS,
  clampEngineOption,
} from './types.ts';
export type {
  AggregateType,
  AggregateWindow,
  AtPoint,
  EngineOptionName,
  EngineOptions,
  InterpolationMode,
  Point,
  RangeOptions,
  Series,
  WritePoint,
} from './types.ts';

/* ---------- Scheduled rollup (§9.2.4) ---------- */
export { ROLLUP_AGGREGATES, ROLLUP_CLAMPS, ROLLUP_DEFAULTS, normalizeRollupOptions } from './rollup.ts';
export type { RollupAggregate, RollupOptions, RollupResult } from './rollup.ts';

/* ---------- Errors ---------- */
export { ERROR_CODE, ERROR_CODE_HTTP_STATUS, RtdbError, isRtdbError } from './errors.ts';
export type { ErrorCode } from './errors.ts';

/* ---------- Data quality (u8 bit field; Storage Design §3.1) ---------- */
export {
  QUALITY,
  QUALITY_DEFAULTS,
  QUALITY_REASON,
  QUALITY_REASON_MASK,
  QUALITY_SEVERITY,
  QUALITY_SEVERITY_MASK,
  QUALITY_SOURCE,
  QUALITY_SOURCE_MASK,
  composeQuality,
  isQualityStored,
  isQualityValue,
  normalizeQualityPolicy,
  qualityReasonOf,
  qualitySeverityOf,
  qualitySourceOf,
  qualityStoreMaxSeverity,
  requireQualityValue,
} from './quality.ts';
export type {
  QualityOnReject,
  QualityPolicy,
  QualityReason,
  QualitySeverity,
  QualitySource,
  QualityStorePolicy,
} from './quality.ts';

/* ---------- Segment file format (§2.5) ---------- */
export {
  BACKFILL_MARKER,
  BLOCK_FLAG,
  BLOCK_HEADER_FIXED_SIZE,
  DATABASE_METRICS_FILE_NAME,
  DAY_METRICS_EXTENSION,
  FORMAT_VERSION,
  FORMAT_VERSION_V2,
  INDEX_ENTRY_FIXED_SIZE,
  INDEX_EXTENSION,
  MAX_SEGMENT_SEQUENCE,
  SEGMENT_EXTENSION,
  SEGMENT_FOOTER_SIZE,
  SEGMENT_HEADER_FLAG,
  SEGMENT_HEADER_SIZE,
  SEGMENT_MAGIC,
  SEGMENT_MAGIC_V2,
  SEGMENT_SEQUENCE_DIGITS,
  SUPPORTED_FORMAT_VERSIONS,
  WAL_EXTENSION,
  blockDataCrc32,
  collectIndexMetricNames,
  crc32,
  createSegmentHeader,
  dateNumberFromTimestamp,
  decodeBlockQualitySection,
  encodeBlockHeader,
  encodeBlockQualitySection,
  encodeIndexEntry,
  encodeIndexRegion,
  encodeSegmentFooter,
  encodeSegmentHeader,
  footerCrc32,
  formatBackfillSegmentFileName,
  formatDateFolderName,
  formatDayMetricsFileName,
  formatSegmentFileName,
  formatWalFileName,
  indexEntryLength,
  indexFileNameOfSegmentFileName,
  isSegmentFileName,
  nextDayTimestampFromDateNumber,
  parseDateFolderName,
  parseIndexRegion,
  parseSegmentFileName,
  parseSegmentFooter,
  parseSegmentHeader,
  timestampFromDateNumber,
  tryParseBlockHeader,
  tryParseBlockValueType,
} from './format.ts';
export type {
  BlockHeader,
  BlockHeaderInput,
  SegmentBlockIndexEntry,
  SegmentFooter,
  SegmentFormatVersion,
  SegmentHeader,
} from './format.ts';

/* ---------- Segment store (§2.3 / §2.6) ---------- */
export { SEGMENT_OPEN_REASON, SegmentStore } from './segment-store.ts';
export type {
  ActiveSegmentHandle,
  BlockAppendMetadata,
  OpenedSegment,
  SealedSegment,
  SegmentOpenReason,
  SegmentStoreOptions,
} from './segment-store.ts';

/* ---------- Segment writer (§2.6) ---------- */
export { SegmentWriter, utf8ByteLength } from './segment-writer.ts';
export type {
  SegmentWriterOptions,
  WriteResult,
  WriterFlushResult,
} from './segment-writer.ts';

/* ---------- Buffer pool (§2.3 / §2.6) ---------- */
export { BUFFER_POOL_CLAMPS, BUFFER_POOL_DEFAULTS, BufferPool } from './pool.ts';
export type { BufferPoolOptions, BufferPoolStats } from './pool.ts';

/* ---------- Segment reader (§2.3) ---------- */
export { SegmentReader } from './segment-reader.ts';
export type {
  BlockLocation,
  SegmentFileDescriptor,
  SegmentInspection,
  SegmentReaderOptions,
} from './segment-reader.ts';

/* ---------- In-memory block index (§2.3) ---------- */
export { MemoryIndex } from './memory-index.ts';
export type { MemoryIndexOptions } from './memory-index.ts';

/* ---------- Data root lock (§2.3 / §2.8) ---------- */
export { DataRootLock, LOCK_FILE_NAME, isProcessAlive } from './lock.ts';
export type { DataRootLockOptions, LockAcquisition, LockOwner } from './lock.ts';

/* ---------- Write-ahead log (§2.5 / §2.6) ---------- */
export {
  WAL_ADOPTED_BATCH_ID,
  WriteAheadLog,
  readWalFileEntries,
  recoverWalFile,
  repairWalFileTail,
} from './wal.ts';
export type {
  WalAppendReceipt,
  WalEntry,
  WalFileRange,
  WalReadReport,
  WalTruncationResult,
  WriteAheadLogOptions,
} from './wal.ts';

/* ---------- Startup recovery (§2.8) ---------- */
export { recoverDataRoot } from './recovery.ts';
export type {
  DatabaseRecoveryReport,
  RecoveryOptions,
  RecoveryReport,
  SegmentRecoveryReport,
  WalRecoveryReport,
} from './recovery.ts';

/* ---------- Encoders ---------- */
export {
  CODEC_ID,
  decodeTimestamps,
  decodeValues,
  encodeTimestamps,
  encodeValues,
  encodeValuesWithCodec,
  TIMESTAMP_CODEC_ID,
} from './encoder/registry.ts';
export type { DecodedValues, EncodableValues, EncodedValues } from './encoder/registry.ts';

export { BitReader, BitWriter } from './encoder/bit-stream.ts';
export {
  ByteReader,
  ByteWriter,
  decodeZigZagBigint,
  decodeZigZagNumber,
  encodeZigZagBigint,
  encodeZigZagNumber,
} from './encoder/varint.ts';
export {
  STRING_ENCODING_MODE,
  decodeStringValues,
  encodeStringValues,
} from './encoder/string-codec.ts';
export { ZLIB_WRAP_CODEC_ID, unwrapZlib, wrapWithZlib } from './encoder/zlib-wrap.ts';
export type { UnwrappedPayload } from './encoder/zlib-wrap.ts';
export { decodeFloat64Values, encodeFloat64Values } from './encoder/gorilla-codec.ts';
export { decodeInt64Values, encodeInt64Values } from './encoder/int64-codec.ts';
export { decodeBoolValues, encodeBoolValues } from './encoder/bool-codec.ts';
export { decodeRawValues, encodeRawValues } from './encoder/raw-codec.ts';
export {
  normalizeBoolValues,
  normalizeFloat64Values,
  normalizeInt64Values,
  normalizeStringValues,
} from './encoder/values.ts';

/* ---------- Engine facade (§2.2) ---------- */
export {
  BACKUP_MANIFEST_FILE_NAME,
  MAX_AGGREGATE_WINDOWS,
  MAX_QUERY_AT_TIMESTAMPS,
  MAX_QUERY_LAST_METRICS,
  QUALITY_FILE_NAME,
  RETENTION_FILE_NAME,
  RtdbEngine,
} from './engine.ts';
export type {
  BackupManifest,
  BackupOptions,
  BackupRange,
  BackupResult,
  DatabaseMetricStats,
  DatabaseRuntimeStats,
  EngineStats,
  MetricMetadataRebuildOptions,
  MetricMetadataRebuildResult,
  MetricSummary,
  RestoreResult,
} from './engine.ts';

/* ---------- On-disk measurement (management API + `rtdbctl size` / `diagnose`) ---------- */
export { diagnoseDataRoot } from './diagnostics.ts';
export type {
  DatabaseDiagnostics,
  DayDiagnostics,
  DiagnosticsReport,
  DiagnosticsTotals,
} from './diagnostics.ts';
export { measureDatabaseSize, readDatabaseRetentionDays } from './size.ts';
export type {
  DatabaseSizeBreakdown,
  DatabaseSizeReport,
  DayFileEntry,
  DaySizeEntry,
  MetadataFileEntry,
} from './size.ts';

/* ---------- Day metric inventory sidecar (§`{yyyyMMdd}.metrics`) ---------- */
export {
  DAY_METRICS_MAX_BYTES,
  DAY_METRICS_VERSION,
  compareUtf8Bytes,
  computeDayMetricsFingerprint,
  dayDirectoryHasPersistableInventory,
  dayDirectoryHasSegmentFiles,
  encodeDayMetricsFile,
  loadDayMetrics,
  readDayMetricsFromSegments,
  writeFileAtomic,
} from './day-metrics.ts';
export type {
  DayMetricsFileRecord,
  DayMetricsLoadOptions,
  DayMetricsSegmentEntry,
  DayMetricsSegmentReadOptions,
  DayMetricsSnapshot,
} from './day-metrics.ts';

/* ---------- Database-level metric metadata (§`{database}/metrics.json`) ---------- */
export {
  DATABASE_METRICS_MAX_BYTES,
  DATABASE_METRICS_VERSION,
  buildDatabaseMetricsRecord,
  computeDatabaseMetricsFingerprint,
  databaseMetricsFilePath,
  encodeDatabaseMetricInfo,
  encodeDatabaseMetricsFile,
  normalizeDatabaseMetricInfo,
  readValidDatabaseMetricsFile,
  refreshDatabaseMetrics,
  validateDatabaseMetricsRecord,
  writeDatabaseMetricsFile,
} from './database-metrics.ts';
export type {
  DatabaseMetricInfo,
  DatabaseMetricsDayEntry,
  DatabaseMetricsFileRecord,
  DatabaseMetricsRefreshOptions,
  DatabaseMetricsRefreshResult,
} from './database-metrics.ts';

/* ---------- Metric aliases (read-side redirect) and tag index ---------- */
export {
  METRIC_ALIASES_FILE_NAME,
  METRIC_ALIASES_MAX_BYTES,
  METRIC_ALIASES_VERSION,
  METRIC_ALIAS_MAX_HOPS,
  encodeMetricAliasesFile,
  hasMetricAliasCycle,
  isValidDatabaseName,
  metricAliasesFilePath,
  normalizeAliases,
  readMetricAliases,
  resolveMetricAlias,
  validateMetricAliasesRecord,
  writeMetricAliases,
} from './metric-alias.ts';
export type { MetricAliasRecord } from './metric-alias.ts';
export {
  TAG_INDEX_FILE_NAME,
  TAG_INDEX_MAX_BYTES,
  TAG_INDEX_VERSION,
  buildTagIndex,
  encodeTagIndexFile,
  queryTagIndex,
  readValidTagIndexFile,
  tagIndexFilePath,
  validateTagIndexRecord,
  writeTagIndexFile,
} from './tag-index.ts';
export type { TagIndexEntry, TagIndexRecord } from './tag-index.ts';

export { compactDatabase } from './compaction.ts';
export type { CompactionOptions, CompactionSummary } from './compaction.ts';
export { reblockDatabase } from './reblock.ts';
export type { ReblockOptions, ReblockSummary } from './reblock.ts';
export {
  RETENTION_PREFIX_MAX_RULES,
  effectiveRetentionDays,
  encodeRetentionPolicyFile,
  normalizeRetentionPrefixes,
  readRetentionPolicyFile,
  writeRetentionPolicyFile,
} from './retention.ts';
export type { RetentionPolicy, RetentionPrefixRule } from './retention.ts';

/* ---------- Retention and operations (§2.9) ---------- */
export {
  ARCHIVE_DIRECTORY_NAME,
  ARCHIVE_FILE_EXTENSION,
  RETENTION_SWEEP_INTERVAL_MS,
  archiveDayDirectory,
  copyDayDirectoriesReplacing,
  copyDirectoryReplacing,
  deleteDayDirectory,
  directoryExists,
  mergeDayDirectories,
  extractTarGzipArchive,
  isDayDirectoryExpired,
  listArchivedDays,
  measureDirectory,
  planExpiredDayDirectories,
  readTarGzipEntries,
  writeTarGzipArchive,
} from './retention.ts';
export type {
  ArchiveResult,
  ArchivedDayEntry,
  DirectoryCopyResult,
  RetentionSweepResult,
  TarEntry,
} from './retention.ts';
