// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Generate the language-neutral golden samples under `spec/fixtures/`.
 *
 * The output is plain text (hex payloads plus expected decoded values), so a Go/Java/Python
 * implementation can validate its codecs and file readers without running Node. Everything is
 * derived from fixed inputs and a fixed clock, which makes the generated files byte-stable and
 * therefore diffable in CI.
 *
 * What is covered:
 *   - `codec/*.json`    one file per codec: input values, payload hex, expected decoded values
 *   - `segment/basic.json`  a sealed segment (5 blocks: f64 + received window, bool, f64 + quality,
 *                           i64, string) with the matching `.idx` mirror and expected query output
 *   - `wal/basic.json`  a WAL file written by the real `WriteAheadLog` plus its parsed entries
 *   - `files/*.json`    user store, token store, lock file, day metric inventory and database metric documents
 *
 * Every sample is verified before it is written: payloads are decoded again, the segment is opened
 * through `SegmentReader.iterateMetricPoints`, and the WAL is parsed by `readWalFileEntries`.
 *
 * Usage (from `rtdb-node/`): `node scripts/gen-spec-fixtures.ts`
 */

import { mkdtempSync, mkdirSync, readFileSync, rmSync, utimesSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { createHash } from 'node:crypto';

import {
  buildDatabaseMetricsRecord,
  computeDatabaseMetricsFingerprint,
  encodeDatabaseMetricsFile,
  readValidDatabaseMetricsFile,
  refreshDatabaseMetrics,
} from '../packages/core/src/database-metrics.ts';
import {
  BLOCK_FLAG,
  FORMAT_VERSION_V2,
  SEGMENT_HEADER_FLAG,
  SEGMENT_MAGIC_V2,
  crc32,
  encodeBlockHeader,
  encodeBlockQualitySection,
  encodeIndexRegion,
  encodeSegmentFooter,
  encodeSegmentHeader,
  DATABASE_METRICS_FILE_NAME,
  formatDayMetricsFileName,
  indexFileNameOfSegmentFileName,
} from '../packages/core/src/format.ts';
import type { SegmentBlockIndexEntry } from '../packages/core/src/format.ts';
import {
  compareUtf8Bytes,
  computeDayMetricsFingerprint,
  encodeDayMetricsFile,
  loadDayMetrics,
} from '../packages/core/src/day-metrics.ts';
import {
  decodeValues,
  encodeValues,
  encodeValuesWithCodec,
} from '../packages/core/src/encoder/registry.ts';
import { CODEC_ID } from '../packages/core/src/encoder/registry.ts';
import {
  TIMESTAMP_CODEC_ID,
  decodeTimestamps,
  encodeTimestamps,
} from '../packages/core/src/encoder/timestamp-codec.ts';
import { SegmentReader } from '../packages/core/src/segment-reader.ts';
import { SegmentStore } from '../packages/core/src/segment-store.ts';
import { ValueType } from '../packages/core/src/types.ts';
import { WriteAheadLog, readWalFileEntries } from '../packages/core/src/wal.ts';
import type { WritePoint } from '../packages/core/src/types.ts';
import { hashPassword } from '../packages/server/src/auth.ts';

/* ---------- Shared constants ---------- */

const OUTPUT_DIRECTORY = join(dirname(fileURLToPath(import.meta.url)), '../../spec/fixtures');
const DATE_NUMBER = 20261205;
/** 2026-12-05T00:00:00.000Z: a fixed clock keeps the generated files byte-stable */
const CREATED_AT = Date.UTC(2026, 11, 5);
const DATABASE = 'fixture_db';
const WAL_DATABASE = 'fixture_wal';

/* ---------- Helpers ---------- */

function toHex(bytes: Uint8Array): string {
  return Buffer.from(bytes).toString('hex');
}

function concatBytes(...parts: readonly Uint8Array[]): Uint8Array {
  let total = 0;
  for (const part of parts) total += part.length;
  const out = new Uint8Array(total);
  let offset = 0;
  for (const part of parts) {
    out.set(part, offset);
    offset += part.length;
  }
  return out;
}

function int64LittleEndian(value: number): Uint8Array {
  const out = new Uint8Array(8);
  new DataView(out.buffer).setBigInt64(0, BigInt(Math.trunc(value)), true);
  return out;
}

function writeJson(relativePath: string, value: unknown): void {
  const absolutePath = join(OUTPUT_DIRECTORY, relativePath);
  mkdirSync(dirname(absolutePath), { recursive: true });
  writeFileSync(absolutePath, `${JSON.stringify(value, null, 2)}\n`, 'utf8');
}

function assertEqual(actual: unknown, expected: unknown, label: string): void {
  const left = JSON.stringify(actual);
  const right = JSON.stringify(expected);
  if (left !== right) {
    throw new Error(`fixture self-check failed (${label}): expected ${right}, actual ${left}`);
  }
}

/* ---------- Codec samples ---------- */

/** Serialize decoded values for JSON (i64 becomes decimal text, bool becomes true/false) */
function valuesToJson(valueType: ValueType, decoded: Float64Array | BigInt64Array | Uint8Array | string[]): unknown[] {
  if (valueType === ValueType.Int64) {
    return Array.from(decoded as BigInt64Array, (value) => value.toString());
  }
  if (valueType === ValueType.Bool) {
    return Array.from(decoded as Uint8Array, (value) => value === 1);
  }
  if (valueType === ValueType.String) {
    return Array.from(decoded as string[]);
  }
  return Array.from(decoded as Float64Array);
}

interface ValueCodecSample {
  name: string;
  valueType: ValueType;
  codecId: number;
  values: Float64Array | BigInt64Array | Uint8Array | string[];
  jsonValues: unknown[];
  /** zlib output differs between encoder versions: decode-only fixtures are not compared byte-wise */
  decodeOnly?: boolean;
  notes: string[];
}

function buildValueCodecSamples(): ValueCodecSample[] {
  const f64Values = new Float64Array([12.5, 12.75, 12.75, 13, 12.875, 13.25, 12.5]);
  const f64Json = Array.from(f64Values);
  const i64Values = new BigInt64Array([0n, -1n, 9007199254740991n, 9007199254740990n, -9007199254740991n]);
  const i64Json = Array.from(i64Values, (value) => value.toString());
  const boolValues = Uint8Array.from([1, 1, 0, 0, 1]);
  const boolJson = Array.from(boolValues, (value) => value === 1);
  const stringValues = ['auto', 'manual', 'auto', 'fault', 'auto'];
  const stringJson = [...stringValues];

  return [
    {
      name: 'f64-gorilla',
      valueType: ValueType.Float64,
      codecId: CODEC_ID.gorillaXor,
      values: f64Values,
      jsonValues: f64Json,
      notes: [
        'MSB-first bit stream; a repeated value costs one zero bit.',
        'A new window writes 5 bits of leading-zero count (clamped to 31), 6 bits of (significand length - 1), then the significand.',
      ],
    },
    {
      name: 'f64-raw',
      valueType: ValueType.Float64,
      codecId: CODEC_ID.raw,
      values: f64Values,
      jsonValues: f64Json,
      notes: ['Raw fallback: 8-byte little-endian IEEE754 per value.'],
    },
    {
      name: 'i64-delta',
      valueType: ValueType.Int64,
      codecId: CODEC_ID.int64Delta,
      values: i64Values,
      jsonValues: i64Json,
      notes: ['First value ZigZag varint, then ZigZag varint deltas; all arithmetic is int64.'],
    },
    {
      name: 'bool-rle',
      valueType: ValueType.Bool,
      codecId: CODEC_ID.boolRle,
      values: boolValues,
      jsonValues: boolJson,
      notes: ['One first-value byte, then alternating run-length varints starting with that value.'],
    },
    {
      name: 'string-dictionary',
      valueType: ValueType.String,
      codecId: CODEC_ID.stringDictionary,
      values: stringValues,
      jsonValues: stringJson,
      notes: ['Mode byte 0 = dictionary (varint size, entries, varint indexes), mode byte 1 = direct length-prefixed strings.'],
    },
    {
      name: 'zlib-wrap',
      valueType: ValueType.Float64,
      codecId: CODEC_ID.zlibWrap,
      values: f64Values,
      jsonValues: f64Json,
      decodeOnly: true,
      notes: [
        'Layout: inner codecId byte followed by a zlib stream (RFC 1950).',
        'Decode-only: the compressed bytes depend on the zlib build, so only round-trip equality is required.',
      ],
    },
  ];
}

function writeCodecFixtures(): void {
  for (const sample of buildValueCodecSamples()) {
    const count = sample.jsonValues.length;
    const payload = encodeValuesWithCodec(sample.codecId, sample.valueType, sample.values, count);
    // Self-check: decode through the registry (which unwraps codecId 4) and compare with the input.
    const decoded = decodeValues(sample.valueType, sample.codecId, payload, count);
    assertEqual(valuesToJson(sample.valueType, decoded), sample.jsonValues, `${sample.name} values`);

    writeJson(`codec/${sample.name}.json`, {
      formatVersion: 1,
      name: sample.name,
      codecId: sample.codecId,
      valueType: sample.valueType,
      count,
      payloadHex: toHex(payload),
      payloadBytes: payload.length,
      expectedValues: sample.jsonValues,
      decodeOnly: sample.decodeOnly === true,
      notes: sample.notes,
    });
  }

  const timestamps = [CREATED_AT, CREATED_AT + 60_000, CREATED_AT + 120_000, CREATED_AT + 180_500, CREATED_AT + 240_500];
  const payload = encodeTimestamps(timestamps, timestamps.length);
  assertEqual(Array.from(decodeTimestamps(payload, timestamps.length)), timestamps, 'timestamps');
  writeJson('codec/timestamps-dod.json', {
    formatVersion: 1,
    name: 'timestamps-dod',
    codecId: TIMESTAMP_CODEC_ID,
    count: timestamps.length,
    payloadHex: toHex(payload),
    payloadBytes: payload.length,
    expectedTimestamps: timestamps,
    decodeOnly: false,
    notes: [
      'First timestamp ZigZag varint, second value the first-order delta, then ZigZag varint delta-of-delta.',
      'Timestamps inside a block are non-decreasing; the write path deduplicates equal (metric, timestamp) pairs.',
    ],
  });
}

/* ---------- Segment sample ---------- */

interface BlockSample {
  metricName: string;
  valueType: ValueType;
  timestamps: number[];
  values: Float64Array | BigInt64Array | Uint8Array | string[];
  jsonValues: unknown[];
  quality?: number[];
  receivedWindow?: { min: number; max: number };
}

interface BuiltBlock {
  sample: BlockSample;
  bytes: Uint8Array;
  valueCodecId: number;
}

function buildBlock(sample: BlockSample, formatVersion: number = 1): BuiltBlock {
  const count = sample.timestamps.length;
  const timestampPayload = encodeTimestamps(sample.timestamps, count);
  const encoded = encodeValues(sample.valueType, sample.values, count);

  let flags = 0;
  let reserved = 0;
  let data = concatBytes(timestampPayload, encoded.payload);
  if (sample.quality !== undefined) {
    if (sample.quality.length !== count) throw new Error(`quality length mismatch for ${sample.metricName}`);
    const quality = encodeBlockQualitySection(sample.quality, formatVersion);
    if (quality.bytes !== null) {
      flags |= BLOCK_FLAG.qualityPresent;
      if (quality.sparse) {
        flags |= BLOCK_FLAG.qualitySparse;
        reserved = quality.bytes.length;
      }
      data = concatBytes(data, quality.bytes);
    }
  }
  if (sample.receivedWindow !== undefined) {
    flags |= BLOCK_FLAG.receivedTime;
    data = concatBytes(
      data,
      int64LittleEndian(sample.receivedWindow.min),
      int64LittleEndian(sample.receivedWindow.max),
    );
  }

  const header = encodeBlockHeader({
    metricName: sample.metricName,
    pointCount: count,
    valueType: sample.valueType,
    timestampCodecId: TIMESTAMP_CODEC_ID,
    valueCodecId: encoded.codecId,
    timestampRawLength: timestampPayload.length,
    valueRawLength: encoded.payload.length,
    timestampMin: sample.timestamps[0],
    timestampMax: sample.timestamps[count - 1],
    flags,
    reserved,
    crc32: crc32(data),
  });

  return { sample, bytes: concatBytes(header, data), valueCodecId: encoded.codecId };
}

function segmentSamples(): BlockSample[] {
  const f64Timestamps = [CREATED_AT, CREATED_AT + 60_000, CREATED_AT + 120_000, CREATED_AT + 180_000, CREATED_AT + 240_000, CREATED_AT + 300_000];
  const f64Values = new Float64Array([12.5, 12.75, 12.75, 13, 12.875, 13.25]);
  const backfillTimestamps = [CREATED_AT + 360_000, CREATED_AT + 420_000, CREATED_AT + 480_000];
  const backfillValues = new Float64Array([13.5, 13.25, 13.5]);
  const boolTimestamps = [CREATED_AT, CREATED_AT + 60_000, CREATED_AT + 120_000, CREATED_AT + 180_000];
  const boolValues = Uint8Array.from([1, 1, 0, 0]);
  const i64Timestamps = [CREATED_AT, CREATED_AT + 1_000, CREATED_AT + 2_000];
  const i64Values = new BigInt64Array([9007199254740991n, -9007199254740991n, 0n]);
  const stringTimestamps = [CREATED_AT, CREATED_AT + 1_000, CREATED_AT + 2_000];
  const stringValues = ['auto', 'manual', 'auto'];

  return [
    {
      metricName: 'station01.powerMeter.kwh',
      valueType: ValueType.Float64,
      timestamps: f64Timestamps,
      values: f64Values,
      jsonValues: Array.from(f64Values),
      receivedWindow: { min: CREATED_AT + 1_000, max: CREATED_AT + 6_000 },
    },
    {
      metricName: 'station01.switch.on',
      valueType: ValueType.Bool,
      timestamps: boolTimestamps,
      values: boolValues,
      jsonValues: Array.from(boolValues, (value) => value === 1),
    },
    {
      metricName: 'station01.powerMeter.kwh',
      valueType: ValueType.Float64,
      timestamps: backfillTimestamps,
      values: backfillValues,
      jsonValues: Array.from(backfillValues),
      quality: [0x00, 0x40, 0x51],
    },
    {
      metricName: 'station01.counter',
      valueType: ValueType.Int64,
      timestamps: i64Timestamps,
      values: i64Values,
      jsonValues: Array.from(i64Values, (value) => value.toString()),
    },
    {
      metricName: 'station01.mode',
      valueType: ValueType.String,
      timestamps: stringTimestamps,
      values: stringValues,
      jsonValues: [...stringValues],
    },
  ];
}

function buildSegmentFile(
  samples: readonly BlockSample[],
  dateNumber = DATE_NUMBER,
  createdAt = CREATED_AT,
  formatVersion: number = 1,
): {
  fileBytes: Uint8Array;
  indexBytes: Uint8Array;
  entries: SegmentBlockIndexEntry[];
  blocks: BuiltBlock[];
  headerFlags: number;
} {
  const blocks: BuiltBlock[] = [];
  for (const sample of samples) {
    blocks.push(buildBlock(sample, formatVersion));
  }

  const headerFlags = blocks.some((block) => block.valueCodecId === CODEC_ID.zlibWrap)
    ? SEGMENT_HEADER_FLAG.zlibBlock
    : 0;
  const headerBytes = encodeSegmentHeader({
    version: formatVersion,
    flags: headerFlags,
    date: dateNumber,
    createdAt,
  });

  const entries: SegmentBlockIndexEntry[] = blocks.map((block, index) => {
    const blockOffset = 32 + blocks.slice(0, index).reduce((total, item) => total + item.bytes.length, 0);
    return {
      metricName: block.sample.metricName,
      offset: blockOffset,
      length: block.bytes.length,
      pointCount: block.sample.timestamps.length,
      timestampMin: block.sample.timestamps[0],
      timestampMax: block.sample.timestamps[block.sample.timestamps.length - 1],
    };
  });

  const footerStart = 32 + blocks.reduce((total, block) => total + block.bytes.length, 0);
  const indexBytes = encodeIndexRegion(entries, formatVersion);
  const footerBytes = encodeSegmentFooter(headerBytes, footerStart + 16);
  const fileBytes = concatBytes(headerBytes, ...blocks.map((block) => block.bytes), footerBytes, indexBytes);
  return { fileBytes, indexBytes, entries, blocks, headerFlags };
}

function verifySegmentWithReader(
  fileBytes: Uint8Array,
  indexBytes: Uint8Array | null,
  samples: readonly BlockSample[],
): void {
  const root = mkdtempSync(join(tmpdir(), 'rtdb-fixture-'));
  try {
    const store = new SegmentStore({ dataDir: root });
    store.ensureDayDirectory(DATABASE, DATE_NUMBER);
    writeFileSync(store.segmentFilePath(DATABASE, DATE_NUMBER, 1), fileBytes);
    // Format v2 seals without a .idx mirror: only version 1 writes the mirror file.
    if (indexBytes !== null) {
      writeFileSync(store.indexFilePathOfSegment(DATABASE, DATE_NUMBER, 1), indexBytes);
    }

    const reader = new SegmentReader({ store });
    const descriptors = reader.listSegments(DATABASE);
    assertEqual(descriptors.length, 1, 'segment count');
    assertEqual(descriptors[0].sealed, true, 'segment sealed');

    const byMetric = new Map<string, Array<{ timestamp: number; value: unknown; quality?: number }>>();
    for (const sample of samples) {
      const list = byMetric.get(sample.metricName) ?? [];
      for (let index = 0; index < sample.timestamps.length; index += 1) {
        list.push({
          timestamp: sample.timestamps[index],
          value: sample.jsonValues[index],
          ...(sample.quality === undefined ? {} : { quality: sample.quality[index] }),
        });
      }
      byMetric.set(sample.metricName, list);
    }

    for (const [metricName, expectedPoints] of byMetric) {
      expectedPoints.sort((left, right) => left.timestamp - right.timestamp);
      const actual = [...reader.iterateMetricPoints(DATABASE, metricName, {
        start: CREATED_AT - 1,
        end: CREATED_AT + 1_000_000,
      })].map((point) => ({
        timestamp: point.timestamp,
        value: typeof point.value === 'bigint'
          ? point.value.toString()
          : typeof point.value === 'boolean'
            ? point.value
            : point.value,
        quality: point.quality ?? 0,
      }));
      const normalizedExpected = expectedPoints.map((point) => ({
        timestamp: point.timestamp,
        value: point.value,
        quality: point.quality ?? 0,
      }));
      assertEqual(actual, normalizedExpected, `segment points for ${metricName}`);
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}

function writeSegmentFixture(): void {
  const samples = segmentSamples();
  const built = buildSegmentFile(samples);
  verifySegmentWithReader(built.fileBytes, built.indexBytes, samples);

  writeJson('segment/basic.json', {
    formatVersion: 1,
    fileName: '20261205-001.seg',
    database: DATABASE,
    date: DATE_NUMBER,
    header: {
      magic: 'SSRTDB01',
      version: 1,
      flags: built.headerFlags,
      createdAt: CREATED_AT,
    },
    fileBytes: built.fileBytes.length,
    fileHex: toHex(built.fileBytes),
    indexBytes: built.indexBytes.length,
    indexHex: toHex(built.indexBytes),
    blocks: built.blocks.map((block, index) => {
      const entry = built.entries[index];
      return {
        offset: entry.offset,
        length: entry.length,
        metricName: block.sample.metricName,
        valueType: block.sample.valueType,
        valueCodecId: block.valueCodecId,
        pointCount: block.sample.timestamps.length,
        timestampMin: entry.timestampMin,
        timestampMax: entry.timestampMax,
        quality: block.sample.quality ?? null,
        receivedWindow: block.sample.receivedWindow ?? null,
      };
    }),
    expectedPoints: samples.map((sample) => ({
      metricName: sample.metricName,
      valueType: sample.valueType,
      points: sample.timestamps.map((timestamp, index) => ({
        t: timestamp,
        v: sample.jsonValues[index],
        ...(sample.quality === undefined ? {} : { q: sample.quality[index] }),
      })),
    })),
    notes: [
      'A sealed segment: 32-byte header, five blocks, 16-byte footer, then the intra-segment index region.',
      'indexHex is byte-identical to the .idx mirror.',
      'Block 3 carries a quality array (flags bit2); block 1 carries a received-time window (flags bit3).',
      'All timestamps belong to the same local day (2026-12-05).',
    ],
  });
}

/* ---------- Segment v2 sample ---------- */

function writeSegmentV2Fixture(): void {
  const sparseTimestamps: number[] = [];
  const sparseValues: number[] = [];
  const sparseQualities: number[] = [];
  for (let index = 0; index < 40; index += 1) {
    sparseTimestamps.push(CREATED_AT + index * 1_000);
    sparseValues.push(index * 0.25);
    sparseQualities.push(index === 3 ? 0x40 : index === 35 ? 0x51 : 0x00);
  }
  const samples: BlockSample[] = [
    {
      metricName: 'station01.powerMeter.kwh',
      valueType: ValueType.Float64,
      timestamps: sparseTimestamps,
      values: Float64Array.from(sparseValues),
      jsonValues: sparseValues,
      quality: sparseQualities,
    },
    {
      metricName: 'station01.mode',
      valueType: ValueType.String,
      timestamps: [CREATED_AT, CREATED_AT + 1_000, CREATED_AT + 2_000],
      values: ['auto', 'manual', 'auto'],
      jsonValues: ['auto', 'manual', 'auto'],
    },
    {
      metricName: 'station01.counter',
      valueType: ValueType.Int64,
      timestamps: [CREATED_AT, CREATED_AT + 1_000, CREATED_AT + 2_000],
      values: new BigInt64Array([12_345n, 12_346n, 12_347n]),
      jsonValues: ['12345', '12346', '12347'],
      // Three non-good flags over three points: sparse would be larger, so v2 keeps the dense array.
      quality: [0x00, 0x40, 0x51],
    },
  ];
  const built = buildSegmentFile(samples, DATE_NUMBER, CREATED_AT, FORMAT_VERSION_V2);
  verifySegmentWithReader(built.fileBytes, null, samples);

  writeJson('segment/v2.json', {
    formatVersion: 2,
    fileName: '20261205-001.seg',
    database: DATABASE,
    date: DATE_NUMBER,
    header: {
      magic: SEGMENT_MAGIC_V2,
      version: 2,
      flags: built.headerFlags,
      createdAt: CREATED_AT,
    },
    fileBytes: built.fileBytes.length,
    fileHex: toHex(built.fileBytes),
    indexBytes: 0,
    indexHex: '',
    blocks: built.blocks.map((block, index) => {
      const entry = built.entries[index];
      return {
        offset: entry.offset,
        length: entry.length,
        metricName: block.sample.metricName,
        valueType: block.sample.valueType,
        valueCodecId: block.valueCodecId,
        pointCount: block.sample.timestamps.length,
        timestampMin: entry.timestampMin,
        timestampMax: entry.timestampMax,
        quality: block.sample.quality ?? null,
        receivedWindow: null,
      };
    }),
    expectedPoints: samples.map((sample) => ({
      metricName: sample.metricName,
      valueType: sample.valueType,
      points: sample.timestamps.map((timestamp, index) => ({
        t: timestamp,
        v: sample.jsonValues[index],
        ...(sample.quality === undefined ? {} : { q: sample.quality[index] }),
      })),
    })),
    notes: [
      'A sealed format v2 segment (SSRTDB02): no `.idx` mirror, the dictionary index region follows the footer inside the segment.',
      'Block 0 has 40 points with two non-good qualities -> sparse quality section (flag bit4, length in header reserved).',
      'Block 2 has three non-good flags over three points -> sparse is larger, so the dense per-point array is kept.',
      'v2 blocks omit the 16-byte receive-time window unless explicitly enabled.',
      'All timestamps belong to the same local day (2026-12-05).',
    ],
  });
}

/* ---------- WAL sample ---------- */

function writeWalFixture(): void {
  const points: WritePoint[] = [
    { metricName: 'station01.powerMeter.kwh', timestamp: CREATED_AT, value: 12.5 },
    { metricName: 'station01.counter', timestamp: CREATED_AT + 1_000, value: 12_345_678_901n },
    { metricName: 'station01.switch.on', timestamp: CREATED_AT + 2_000, value: true },
    { metricName: 'station01.mode', timestamp: CREATED_AT + 3_000, value: 'manual' },
    { metricName: 'station01.powerMeter.kwh', timestamp: CREATED_AT + 4_000, value: 12.75, quality: 0x40 },
  ];

  const root = mkdtempSync(join(tmpdir(), 'rtdb-fixture-wal-'));
  try {
    const store = new SegmentStore({ dataDir: root });
    const wal = new WriteAheadLog({ store, database: WAL_DATABASE, fsyncPolicy: 'none' });
    wal.append(points);
    wal.close();

    const walFilePath = store.walFilePath(WAL_DATABASE, DATE_NUMBER);
    const fileBytes = new Uint8Array(readFileSync(walFilePath));
    const report = readWalFileEntries(walFilePath, DATE_NUMBER);
    assertEqual(report.discardedTailBytes, 0, 'wal tail');
    assertEqual(
      report.entries.map((entry) => ({
        m: entry.metricName,
        t: entry.timestamp,
        v: typeof entry.value === 'bigint' ? entry.value.toString() : entry.value,
        q: entry.quality,
      })),
      points.map((point) => ({
        m: point.metricName,
        t: point.timestamp,
        v: typeof point.value === 'bigint' ? point.value.toString() : point.value,
        q: point.quality ?? 0,
      })),
      'wal entries',
    );

    writeJson('wal/basic.json', {
      formatVersion: 1,
      fileName: '20261205.wal',
      date: DATE_NUMBER,
      fileBytes: fileBytes.length,
      fileHex: toHex(fileBytes),
      lineCount: points.length,
      discardedTailBytes: report.discardedTailBytes,
      expectedEntries: points.map((point) => ({
        m: point.metricName,
        t: point.timestamp,
        v: typeof point.value === 'bigint' ? point.value.toString() : point.value,
        ...(typeof point.value === 'bigint' ? { vt: 2 } : {}),
        ...(point.quality === undefined || point.quality === 0 ? {} : { q: point.quality }),
      })),
      notes: [
        'JSON Lines, one point per line, UTF-8, LF terminated; i64 is decimal text with vt=2.',
        'Written by WriteAheadLog.append with fsyncPolicy=none; the batch ledger itself is memory-only.',
      ],
    });
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}

/* ---------- Auth and lock file samples ---------- */

function writeFileFixtures(): void {
  const salt = Buffer.from('00112233445566778899aabbccddeeff', 'hex');
  const passwordHash = hashPassword('ss-rtdb', salt);
  writeJson('files/users.json', {
    fileName: 'rtdb-users.json',
    document: {
      users: [
        {
          username: 'admin',
          role: 'admin',
          passwordHash,
          enabled: true,
          createdAt: CREATED_AT,
          updatedAt: CREATED_AT,
        },
        {
          username: 'collector',
          role: 'write',
          passwordHash,
          enabled: true,
          createdAt: CREATED_AT + 1_000,
          updatedAt: CREATED_AT + 1_000,
        },
      ],
    },
    password: 'ss-rtdb',
    notes: [
      'passwordHash is scrypt$N$r$p$saltHex$hashHex with N=16384, r=8, p=1, 16-byte salt, 64-byte key.',
      'The password field is the plaintext used to generate both hashes; a reader must verify it successfully.',
    ],
  });

  const plaintextToken = '3f'.repeat(32);
  writeJson('files/tokens.json', {
    fileName: 'rtdb-tokens.json',
    plaintextToken,
    document: {
      tokens: [
        {
          tokenId: '0f0b0c1a-6c2c-4c39-9d3e-4f1e6a1b2c3d',
          user: 'collector',
          role: 'write',
          tokenHash: createHash('sha256').update(plaintextToken).digest('hex'),
          label: 'fixture',
          createdAt: CREATED_AT,
          expiresAt: null,
          revokedAt: null,
        },
      ],
    },
    notes: [
      'tokenHash is the lowercase SHA-256 hex of plaintextToken; the plaintext itself is never stored.',
      'lastUsedAt is memory-only and must not appear on disk.',
    ],
  });

  writeJson('files/lock.json', {
    fileName: 'lock',
    document: { processId: 4242, acquiredAt: CREATED_AT },
    notes: [
      'Created with O_CREAT|O_EXCL; a lock whose processId no longer exists is stale and may be reclaimed.',
      'A live owner means the data root is in use (E_DB_LOCKED).',
    ],
  });
}

/* ---------- Day metric inventory sample ---------- */

/** Metric names chosen to exercise UTF-8 byte ordering (byte mode vs UTF-16) and JSON escaping */
function dayMetricsTrickySamples(): BlockSample[] {
  const metricNames = ['alpha', 'zeta', '中文.指标', 'quote"back\\slash', 'a<b&c', '\ufffd', '😀'];
  return metricNames.map((metricName, index) => {
    const timestamps = [CREATED_AT + index * 1_000, CREATED_AT + index * 1_000 + 500];
    const values = new Float64Array([index + 0.5, index + 1.5]);
    return {
      metricName,
      valueType: ValueType.Float64,
      timestamps,
      values,
      jsonValues: Array.from(values),
    };
  });
}

function dayMetricsBackfillSamples(): BlockSample[] {
  const timestamps = [CREATED_AT + 600_000, CREATED_AT + 660_000];
  const values = new Float64Array([4.5, 5.5]);
  return [
    {
      metricName: 'station01.backfill',
      valueType: ValueType.Float64,
      timestamps,
      values,
      jsonValues: Array.from(values),
    },
  ];
}

function writeDayMetricsFixture(): void {
  const primarySamples = segmentSamples();
  const primary = buildSegmentFile(primarySamples);
  const trickySamples = dayMetricsTrickySamples();
  const tricky = buildSegmentFile(trickySamples);
  const backfillSamples = dayMetricsBackfillSamples();
  const backfill = buildSegmentFile(backfillSamples);

  // Whole-second mtimes keep the fingerprint deterministic across filesystems (NTFS/Unix ms precision).
  const segments = [
    { fileName: '20261205-001.seg', mtimeMs: CREATED_AT + 1_000, built: primary },
    { fileName: '20261205-002.seg', mtimeMs: CREATED_AT + 2_000, built: tricky },
    { fileName: '20261205.bfill.seg', mtimeMs: CREATED_AT + 3_000, built: backfill },
  ];
  const allSamples = [...primarySamples, ...trickySamples, ...backfillSamples];
  const names = new Set<string>();
  for (const sample of allSamples) names.add(sample.metricName);
  const expectedMetrics = [...names].sort(compareUtf8Bytes);
  const expectedFingerprint = computeDayMetricsFingerprint(
    segments.map((segment) => ({
      name: segment.fileName,
      size: segment.built.fileBytes.length,
      mtimeMs: segment.mtimeMs,
    })),
  );
  const fileJson = encodeDayMetricsFile({
    version: 1,
    day: DATE_NUMBER,
    fingerprint: expectedFingerprint,
    metrics: expectedMetrics,
  });
  const fileBytes = Buffer.from(fileJson, 'utf8');

  // Self-check: write the real day directory, consume the sidecar as-is, then delete it and rebuild.
  const root = mkdtempSync(join(tmpdir(), 'rtdb-day-metrics-fixture-'));
  try {
    const store = new SegmentStore({ dataDir: root });
    store.ensureDayDirectory(DATABASE, DATE_NUMBER);
    const dayDirectory = store.dayDirectoryPath(DATABASE, DATE_NUMBER);
    for (const segment of segments) {
      const segmentPath = join(dayDirectory, segment.fileName);
      const indexPath = join(dayDirectory, indexFileNameOfSegmentFileName(segment.fileName));
      writeFileSync(segmentPath, segment.built.fileBytes);
      writeFileSync(indexPath, segment.built.indexBytes);
      const when = new Date(segment.mtimeMs);
      utimesSync(segmentPath, when, when);
    }
    const reader = new SegmentReader({ store });
    const sidecarPath = join(dayDirectory, formatDayMetricsFileName(DATE_NUMBER));
    writeFileSync(sidecarPath, fileBytes);
    const reused = loadDayMetrics({
      store,
      reader,
      database: DATABASE,
      dateNumber: DATE_NUMBER,
      persist: false,
    });
    assertEqual(reused.rebuilt, false, 'day metrics reused rebuilt');
    assertEqual(reused.persisted, false, 'day metrics reused persisted');
    assertEqual(reused.fingerprint, expectedFingerprint, 'day metrics reused fingerprint');
    assertEqual(reused.metrics, expectedMetrics, 'day metrics reused metrics');

    rmSync(sidecarPath);
    const rebuilt = loadDayMetrics({
      store,
      reader,
      database: DATABASE,
      dateNumber: DATE_NUMBER,
      persist: true,
    });
    assertEqual(rebuilt.rebuilt, true, 'day metrics rebuilt rebuilt');
    assertEqual(rebuilt.persisted, true, 'day metrics rebuilt persisted');
    assertEqual(rebuilt.metrics, expectedMetrics, 'day metrics rebuilt metrics');
    assertEqual(readFileSync(sidecarPath, 'utf8'), fileJson, 'day metrics written bytes');
    store.close();
  } finally {
    rmSync(root, { recursive: true, force: true });
  }

  writeJson('files/day-metrics.json', {
    formatVersion: 1,
    fileName: formatDayMetricsFileName(DATE_NUMBER),
    database: DATABASE,
    date: DATE_NUMBER,
    segments: segments.map((segment) => ({
      fileName: segment.fileName,
      fileBytes: segment.built.fileBytes.length,
      mtimeMs: segment.mtimeMs,
      fileHex: toHex(segment.built.fileBytes),
      indexBytes: segment.built.indexBytes.length,
      indexHex: toHex(segment.built.indexBytes),
    })),
    expectedMetrics,
    expectedFingerprint,
    fileBytes: fileBytes.length,
    fileHex: toHex(fileBytes),
    fileJson,
    notes: [
      'Day metric inventory sidecar {yyyyMMdd}/{yyyyMMdd}.metrics (spec/format/day-metrics-v1.md): compact UTF-8 JSON, no trailing newline.',
      'Fingerprint covers the primary segments plus the reserved backfill segment, sorted by file name, as SHA-256 over name\\0size\\0mtimeMs\\n.',
      'expectedMetrics is deduplicated and sorted by UTF-8 byte order (not UTF-16); the tricky names exercise escaping and byte sorting.',
      'A consumer must set each segment mtime to mtimeMs, write fileHex as the segment, indexHex as its .idx mirror, and place fileHex as the sidecar.',
    ],
  });
}

/* ---------- Database-level metric metadata sample ---------- */

/** A second day whose metric names overlap with the tricky day to exercise union deduplication */
function databaseMetricsEarlySamples(): BlockSample[] {
  const base = CREATED_AT - 86_400_000;
  return ['alpha', 'station01.backfill'].map((metricName, index) => {
    const timestamps = [base + index * 1_000, base + index * 1_000 + 500];
    const values = new Float64Array([index + 0.5, index + 1.5]);
    return {
      metricName,
      valueType: ValueType.Float64,
      timestamps,
      values,
      jsonValues: Array.from(values),
    };
  });
}

function writeDatabaseMetricsFixture(): void {
  const earlyDate = DATE_NUMBER - 1;
  const earlyBase = CREATED_AT - 86_400_000;
  const lateSamples = dayMetricsTrickySamples();
  const earlySamples = databaseMetricsEarlySamples();
  const lateSegment = {
    dateNumber: DATE_NUMBER,
    fileName: `${DATE_NUMBER}-001.seg`,
    mtimeMs: CREATED_AT + 1_000,
    built: buildSegmentFile(lateSamples),
  };
  const earlySegment = {
    dateNumber: earlyDate,
    fileName: `${earlyDate}-001.seg`,
    mtimeMs: earlyBase + 1_000,
    built: buildSegmentFile(earlySamples, earlyDate, earlyBase),
  };

  const days = [
    {
      dateNumber: earlyDate,
      fileName: formatDayMetricsFileName(earlyDate),
      segments: [earlySegment],
      samples: earlySamples,
    },
    {
      dateNumber: DATE_NUMBER,
      fileName: formatDayMetricsFileName(DATE_NUMBER),
      segments: [lateSegment],
      samples: lateSamples,
    },
  ].map((day) => {
    const fingerprint = computeDayMetricsFingerprint(
      day.segments.map((segment) => ({
        name: segment.fileName,
        size: segment.built.fileBytes.length,
        mtimeMs: segment.mtimeMs,
      })),
    );
    const metrics = [...new Set(day.samples.map((sample) => sample.metricName))].sort(compareUtf8Bytes);
    const sidecarJson = encodeDayMetricsFile({
      version: 1,
      day: day.dateNumber,
      fingerprint,
      metrics,
    });
    return { ...day, fingerprint, metrics, sidecarJson };
  });

  const record = buildDatabaseMetricsRecord(
    DATABASE,
    days.map((day) => ({ day: day.dateNumber, fingerprint: day.fingerprint, metrics: day.metrics })),
  );
  const fileJson = encodeDatabaseMetricsFile(record);
  const fileBytes = Buffer.from(fileJson, 'utf8');

  // Self-check: the Go/Java consumer writes the fixture segments + sidecars, then rebuilds metrics.json.
  const root = mkdtempSync(join(tmpdir(), 'rtdb-database-metrics-fixture-'));
  try {
    const store = new SegmentStore({ dataDir: root });
    for (const day of days) {
      store.ensureDayDirectory(DATABASE, day.dateNumber);
      const dayDirectory = store.dayDirectoryPath(DATABASE, day.dateNumber);
      for (const segment of day.segments) {
        const segmentPath = join(dayDirectory, segment.fileName);
        const indexPath = join(dayDirectory, indexFileNameOfSegmentFileName(segment.fileName));
        writeFileSync(segmentPath, segment.built.fileBytes);
        writeFileSync(indexPath, segment.built.indexBytes);
        const when = new Date(segment.mtimeMs);
        utimesSync(segmentPath, when, when);
      }
      writeFileSync(join(dayDirectory, day.fileName), day.sidecarJson, 'utf8');
    }
    const reader = new SegmentReader({ store });
    const metricsPath = join(store.databaseDirectoryPath(DATABASE), DATABASE_METRICS_FILE_NAME);
    writeFileSync(metricsPath, fileBytes);
    assertEqual(
      readValidDatabaseMetricsFile(store.databaseDirectoryPath(DATABASE), DATABASE),
      record,
      'database metrics fixture read',
    );
    assertEqual(computeDatabaseMetricsFingerprint(record.days, record.metricInfo), record.fingerprint, 'database fingerprint');

    rmSync(metricsPath);
    const fromSidecars = refreshDatabaseMetrics({ store, reader, database: DATABASE, excludedDays: new Set() });
    assertEqual(fromSidecars.rebuiltDays, [], 'database fixture reused sidecars');
    assertEqual(readFileSync(metricsPath, 'utf8'), fileJson, 'database fixture rebuilt from sidecars');

    for (const day of days) {
      rmSync(join(store.dayDirectoryPath(DATABASE, day.dateNumber), day.fileName));
    }
    rmSync(metricsPath);
    const fromSegments = refreshDatabaseMetrics({ store, reader, database: DATABASE, excludedDays: new Set() });
    assertEqual(fromSegments.rebuiltDays, days.map((day) => day.dateNumber), 'database fixture rebuilt days');
    assertEqual(readFileSync(metricsPath, 'utf8'), fileJson, 'database fixture rebuilt from segments');
    for (const day of days) {
      assertEqual(
        readFileSync(join(store.dayDirectoryPath(DATABASE, day.dateNumber), day.fileName), 'utf8'),
        day.sidecarJson,
        `day ${day.dateNumber} sidecar bytes`,
      );
    }
    store.close();
  } finally {
    rmSync(root, { recursive: true, force: true });
  }

  writeJson('files/database-metrics.json', {
    formatVersion: 1,
    fileName: DATABASE_METRICS_FILE_NAME,
    database: DATABASE,
    days: days.map((day) => ({
      dateNumber: day.dateNumber,
      sidecarFileName: day.fileName,
      sidecarJson: day.sidecarJson,
      sidecarHex: Buffer.from(day.sidecarJson, 'utf8').toString('hex'),
      fingerprint: day.fingerprint,
      metrics: day.metrics,
      segments: day.segments.map((segment) => ({
        fileName: segment.fileName,
        fileBytes: segment.built.fileBytes.length,
        mtimeMs: segment.mtimeMs,
        fileHex: toHex(segment.built.fileBytes),
        indexBytes: segment.built.indexBytes.length,
        indexHex: toHex(segment.built.indexBytes),
      })),
    })),
    expectedDays: record.days,
    expectedMetrics: record.metrics,
    expectedFingerprint: record.fingerprint,
    fileBytes: fileBytes.length,
    fileHex: fileBytes.toString('hex'),
    fileJson,
    notes: [
      'Database-level metric metadata {database}/metrics.json (spec/format/database-metrics-v1.md): compact UTF-8 JSON, no trailing newline.',
      'days are sorted by yyyyMMdd; metrics is the UTF-8-byte-sorted union of all day inventories; fingerprint is SHA-256 over decimal(day)\\0dayFingerprint\\n in ascending day order.',
      'Write segments[] with the given mtimeMs, then sidecarJson; metrics.json must validate as-is and rebuild to identical bytes from either the sidecars or the segments.',
      'The overlapping alpha metric exercises union deduplication; the tricky names exercise UTF-8 ordering and JSON escaping.',
    ],
  });
}

/* ---------- Entry point ---------- */

function main(): void {
  writeCodecFixtures();
  writeSegmentFixture();
  writeSegmentV2Fixture();
  writeWalFixture();
  writeFileFixtures();
  writeDayMetricsFixture();
  writeDatabaseMetricsFixture();
  process.stdout.write(`spec fixtures written to ${OUTPUT_DIRECTORY}\n`);
}

main();
