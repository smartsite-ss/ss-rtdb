// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Benchmark B8: day metric inventory (`metricCount`) cold rebuild vs sidecar / cache hit.
 *
 * Builds synthetic multi-month × multi-metric × multi-block day directories (several sealed
 * segments per day, many blocks per segment, two f64 points per block), then measures three paths:
 *   1. cold rebuild: a fresh engine with no `.metrics` sidecars rebuilds every day from `.idx`
 *      and persists the sidecars;
 *   2. sidecar read: another fresh engine (empty metricCount cache) reads only the persisted
 *      sidecars, without scanning any segment index;
 *   3. cache hit: a repeated call on the same engine returns the cached union in O(1).
 *
 * Pass: every path reports the expected distinct metric count and both warm paths are faster than
 * the cold rebuild (sidecar speedup >= 1.5x).
 */

import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

import {
  CODEC_ID,
  SEGMENT_HEADER_FLAG,
  TIMESTAMP_CODEC_ID,
  ValueType,
  crc32,
  dateNumberFromTimestamp,
  encodeBlockHeader,
  encodeIndexRegion,
  encodeSegmentFooter,
  encodeSegmentHeader,
  encodeTimestamps,
  encodeValues,
  formatDateFolderName,
  formatSegmentFileName,
  indexFileNameOfSegmentFileName,
} from '../../packages/core/src/index.ts';
import type { SegmentBlockIndexEntry } from '../../packages/core/src/index.ts';
import {
  createBenchmarkDataDir,
  humanMillis,
  humanRatio,
  openBenchmarkEngine,
  removeBenchmarkDataDir,
  scaleValue,
} from './benchmark-utils.ts';
import type { BenchmarkMetricLine, BenchmarkResult, BenchmarkScale } from './benchmark-utils.ts';

const DAY_MS = 24 * 60 * 60 * 1000;
const MINIMUM_SIDECAR_SPEEDUP = 1.5;

interface BlockSpec {
  metricName: string;
  timestamp: number;
  ordinal: number;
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

/** Encode a sealed segment (header + blocks + footer + index region) for one day slice. */
function buildSealedSegment(blocks: readonly BlockSpec[], dateNumber: number, createdAt: number): {
  fileBytes: Uint8Array;
  indexBytes: Uint8Array;
} {
  const encodedBlocks: Array<{ bytes: Uint8Array; entry: SegmentBlockIndexEntry }> = [];
  let headerFlags = 0;
  for (const block of blocks) {
    const timestamps = [block.timestamp, block.timestamp + 1];
    const values = Float64Array.from([block.ordinal, block.ordinal + 0.5]);
    const timestampPayload = encodeTimestamps(timestamps, timestamps.length);
    const encoded = encodeValues(ValueType.Float64, values, timestamps.length);
    if (encoded.codecId === CODEC_ID.zlibWrap) headerFlags |= SEGMENT_HEADER_FLAG.zlibBlock;
    const data = concatBytes(timestampPayload, encoded.payload);
    const header = encodeBlockHeader({
      metricName: block.metricName,
      pointCount: timestamps.length,
      valueType: ValueType.Float64,
      timestampCodecId: TIMESTAMP_CODEC_ID,
      valueCodecId: encoded.codecId,
      timestampRawLength: timestampPayload.length,
      valueRawLength: encoded.payload.length,
      timestampMin: timestamps[0],
      timestampMax: timestamps[timestamps.length - 1],
      flags: 0,
      crc32: crc32(data),
    });
    encodedBlocks.push({
      bytes: concatBytes(header, data),
      entry: {
        metricName: block.metricName,
        offset: 0,
        length: header.length + data.length,
        pointCount: timestamps.length,
        timestampMin: timestamps[0],
        timestampMax: timestamps[timestamps.length - 1],
      },
    });
  }

  let blockOffset = 32;
  const entries: SegmentBlockIndexEntry[] = encodedBlocks.map((block) => {
    const entry = { ...block.entry, offset: blockOffset };
    blockOffset += block.bytes.length;
    return entry;
  });
  const headerBytes = encodeSegmentHeader({
    version: 1,
    flags: headerFlags,
    date: dateNumber,
    createdAt,
  });
  const footerStart = blockOffset;
  const indexBytes = encodeIndexRegion(entries);
  const footerBytes = encodeSegmentFooter(headerBytes, footerStart + 16);
  const fileBytes = concatBytes(
    headerBytes,
    ...encodedBlocks.map((block) => block.bytes),
    footerBytes,
    indexBytes,
  );
  return { fileBytes, indexBytes };
}

/** Run benchmark B8. */
export async function runB8MetricCount(scale: BenchmarkScale): Promise<BenchmarkResult> {
  const startedAt = performance.now();
  const days = scaleValue(scale, 14, 60);
  const metricsPerDay = scaleValue(scale, 64, 128);
  const blocksPerMetric = scaleValue(scale, 8, 16);
  const segmentsPerDay = scaleValue(scale, 4, 8);
  const totalBlocks = days * metricsPerDay * blocksPerMetric;
  const expectedCount = metricsPerDay + days;
  const dataDir = createBenchmarkDataDir('b8');
  const database = 'b8';
  const baseDay = new Date(2020, 0, 1, 1, 0, 0).getTime();
  const measurements: Record<string, number> = {};
  const metricLines: BenchmarkMetricLine[] = [];
  const notes: string[] = [
    'Synthetic data: sealed segments only, multiple blocks per metric per day, two f64 points per block',
    'Cold rebuild scans every segment .idx and writes one .metrics sidecar per historical day',
    'Sidecar read uses a fresh engine (empty metricCount cache); cache hit repeats on the same engine',
  ];
  let passed = false;

  try {
    for (let dayIndex = 0; dayIndex < days; dayIndex += 1) {
      const dayBase = baseDay + dayIndex * DAY_MS;
      const dateNumber = dateNumberFromTimestamp(dayBase);
      const dayLabel = formatDateFolderName(dateNumber);
      const dayDirectory = join(dataDir, database, dayLabel);
      mkdirSync(dayDirectory, { recursive: true });

      const blocks: BlockSpec[] = [];
      let ordinal = 0;
      for (let metricIndex = 0; metricIndex < metricsPerDay; metricIndex += 1) {
        const metricName = `bench.b8.m${String(metricIndex).padStart(3, '0')}`;
        for (let blockIndex = 0; blockIndex < blocksPerMetric; blockIndex += 1) {
          blocks.push({ metricName, timestamp: dayBase + ordinal * 1000, ordinal });
          ordinal += 1;
        }
      }
      blocks.push({
        metricName: `bench.b8.day${dayIndex}.extra`,
        timestamp: dayBase + ordinal * 1000,
        ordinal,
      });

      const blocksPerSegment = Math.ceil(blocks.length / segmentsPerDay);
      let sequence = 1;
      for (let start = 0; start < blocks.length; start += blocksPerSegment) {
        const slice = blocks.slice(start, start + blocksPerSegment);
        const built = buildSealedSegment(slice, dateNumber, dayBase);
        const fileName = formatSegmentFileName(dateNumber, sequence);
        writeFileSync(join(dayDirectory, fileName), built.fileBytes);
        writeFileSync(join(dayDirectory, indexFileNameOfSegmentFileName(fileName)), built.indexBytes);
        sequence += 1;
      }
    }

    const coldEngine = await openBenchmarkEngine({ dataDir });
    let coldCount = 0;
    let coldRebuildMs = 0;
    try {
      const coldStartedAt = performance.now();
      coldCount = await coldEngine.metricCount(database);
      coldRebuildMs = performance.now() - coldStartedAt;
    } finally {
      await coldEngine.close();
    }

    const sidecarEngine = await openBenchmarkEngine({ dataDir });
    let sidecarCount = 0;
    let sidecarReadMs = 0;
    let cacheCount = 0;
    let cachedRepeatMs = 0;
    try {
      const sidecarStartedAt = performance.now();
      sidecarCount = await sidecarEngine.metricCount(database);
      sidecarReadMs = performance.now() - sidecarStartedAt;
      const cachedStartedAt = performance.now();
      cacheCount = await sidecarEngine.metricCount(database);
      cachedRepeatMs = performance.now() - cachedStartedAt;
    } finally {
      await sidecarEngine.close();
    }

    const countsCorrect = coldCount === expectedCount && sidecarCount === expectedCount && cacheCount === expectedCount;
    const speedup = coldRebuildMs / Math.max(sidecarReadMs, 0.0001);
    passed = countsCorrect && speedup >= MINIMUM_SIDECAR_SPEEDUP && cachedRepeatMs < coldRebuildMs;

    measurements['coldRebuildMs'] = coldRebuildMs;
    measurements['sidecarReadMs'] = sidecarReadMs;
    measurements['cachedRepeatMs'] = cachedRepeatMs;
    measurements['sidecarSpeedup'] = speedup;
    measurements['metricCount'] = expectedCount;
    measurements['blocks'] = totalBlocks;

    metricLines.push(
      {
        label: 'scale',
        value: `${days} days x ${metricsPerDay} metrics x ${blocksPerMetric} blocks/metric (${totalBlocks} blocks, ${segmentsPerDay} segments/day)`,
      },
      {
        label: 'metricCount result',
        value: `${coldCount} / ${sidecarCount} / ${cacheCount} (expected ${expectedCount})`,
      },
      { label: 'cold rebuild + sidecar write', value: humanMillis(coldRebuildMs) },
      { label: 'sidecar read (fresh engine)', value: humanMillis(sidecarReadMs) },
      { label: 'cache hit (same engine)', value: humanMillis(cachedRepeatMs) },
      { label: 'sidecar speedup', value: humanRatio(speedup) },
    );
  } catch (error) {
    notes.push(`Execution failed: ${error instanceof Error ? error.message : String(error)}`);
  } finally {
    removeBenchmarkDataDir(dataDir);
  }

  return {
    name: 'B8',
    title: 'Day metric inventory: cold rebuild vs sidecar read / cache hit',
    passed,
    elapsedMs: performance.now() - startedAt,
    threshold: `counts correct, sidecar speedup >= ${MINIMUM_SIDECAR_SPEEDUP.toFixed(1)}x and cache hit faster than cold rebuild`,
    metrics: metricLines,
    notes,
    measurements,
  };
}
