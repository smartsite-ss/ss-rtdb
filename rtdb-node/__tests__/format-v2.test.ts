// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Format v2 tests (spec/format/segment-v2.md): v2 segment magic, sparse quality sections, the
 * dictionary index region, and an engine round trip that reads v2 segments back through a default
 * (v1) engine, the reader and the diagnostics scanner.
 */

import assert from 'node:assert/strict';
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, describe, it } from 'node:test';

import { compactDatabase } from '../packages/core/src/compaction.ts';
import { diagnoseDataRoot } from '../packages/core/src/diagnostics.ts';
import { RtdbEngine } from '../packages/core/src/engine.ts';
import { isRtdbError } from '../packages/core/src/errors.ts';
import {
  BLOCK_FLAG,
  FORMAT_VERSION_V2,
  SEGMENT_MAGIC_V2,
  createSegmentHeader,
  decodeBlockQualitySection,
  encodeBlockQualitySection,
  encodeIndexRegion,
  encodeSegmentHeader,
  parseIndexRegion,
  parseSegmentHeader,
  collectIndexMetricNames,
  tryParseBlockHeader,
} from '../packages/core/src/format.ts';
import type { SegmentBlockIndexEntry } from '../packages/core/src/format.ts';

const rootDirectory = mkdtempSync(join(tmpdir(), 'ss-rtdb-format-v2-'));
let caseCounter = 0;

after(() => {
  rmSync(rootDirectory, { recursive: true, force: true });
});

function makeDataDir(): string {
  caseCounter += 1;
  return join(mkdtempSync(join(rootDirectory, `case-${caseCounter}-`)), 'data');
}

describe('format v2 header and sparse quality section', () => {
  it('writes the SSRTDB02 magic for version 2 and rejects a magic/version mismatch', () => {
    const headerBytes = encodeSegmentHeader(createSegmentHeader(20261220, 1796428800000, FORMAT_VERSION_V2));
    assert.equal(Buffer.from(headerBytes.subarray(0, 8)).toString('latin1'), SEGMENT_MAGIC_V2);
    const parsed = parseSegmentHeader(headerBytes, 0);
    assert.equal(parsed.version, FORMAT_VERSION_V2);

    const mismatched = new Uint8Array(headerBytes);
    mismatched.set(Buffer.from('SSRTDB01', 'latin1'), 0);
    assert.throws(
      () => parseSegmentHeader(mismatched, 0),
      (error) => isRtdbError(error),
      'a v1 magic with version 2 must be rejected',
    );
  });

  it('encodes a sparse quality section in v2 and a dense one in v1', () => {
    const qualities = new Array<number>(100).fill(0);
    qualities[10] = 0x40;
    qualities[99] = 0x51;
    const v1 = encodeBlockQualitySection(qualities, 1);
    assert.equal(v1.sparse, false);
    assert.equal(v1.bytes?.length, 100);
    assert.deepEqual([...(decodeBlockQualitySection(v1.bytes!, 100, false))], qualities);

    const v2 = encodeBlockQualitySection(qualities, FORMAT_VERSION_V2);
    assert.equal(v2.sparse, true);
    assert.equal(v2.bytes?.length, 4 + 2 * 5);
    assert.deepEqual([...decodeBlockQualitySection(v2.bytes!, 100, true)], qualities);

    const allGood = encodeBlockQualitySection(new Array<number>(100).fill(0), FORMAT_VERSION_V2);
    assert.equal(allGood.bytes, null);
  });

  it('falls back to dense quality when sparse would be larger, and rejects corrupt sparse payloads', () => {
    const qualities = [0, 0x40, 0, 0x51, 0];
    const encoded = encodeBlockQualitySection(qualities, FORMAT_VERSION_V2);
    assert.equal(encoded.sparse, false);
    assert.deepEqual([...encoded.bytes!], qualities);

    const sparse = encodeBlockQualitySection(
      [0, 0, 0, 0, 0, 0, 0, 0, 0, 0x40],
      FORMAT_VERSION_V2,
    );
    const truncated = sparse.bytes!.subarray(0, sparse.bytes!.length - 1);
    assert.throws(
      () => decodeBlockQualitySection(truncated, 10, true),
      (error) => isRtdbError(error),
    );
    const corrupt = new Uint8Array(sparse.bytes!);
    new DataView(corrupt.buffer).setUint32(0, 5, true);
    assert.throws(
      () => decodeBlockQualitySection(corrupt, 10, true),
      (error) => isRtdbError(error),
    );
  });
});

describe('format v2 dictionary index region', () => {
  const entries: SegmentBlockIndexEntry[] = [];
  const metrics = ['plant.a', 'plant.b', 'plant.a', 'plant.c', 'plant.b'];
  for (let index = 0; index < metrics.length; index += 1) {
    entries.push({
      metricName: metrics[index],
      offset: 32 + index * 128,
      length: 96,
      pointCount: 10 + index,
      timestampMin: 1796428800000 + index * 1000,
      timestampMax: 1796428809000 + index * 1000,
    });
  }

  it('round-trips entries and metric names through the v2 dictionary encoding', () => {
    const region = encodeIndexRegion(entries, FORMAT_VERSION_V2);
    const v1Region = encodeIndexRegion(entries, 1);
    assert.ok(region.length < v1Region.length, 'the dictionary index must be smaller than v1');
    assert.deepEqual(parseIndexRegion(region, 0, region.length, FORMAT_VERSION_V2), entries);
    assert.deepEqual(
      collectIndexMetricNames(region, 0, region.length, FORMAT_VERSION_V2),
      ['plant.a', 'plant.b', 'plant.a', 'plant.c', 'plant.b'],
    );
  });

  it('rejects a truncated v2 index region and out-of-range metric ids', () => {
    const region = encodeIndexRegion(entries, FORMAT_VERSION_V2);
    assert.throws(
      () => parseIndexRegion(region, 0, region.length - 1, FORMAT_VERSION_V2),
      (error) => isRtdbError(error),
    );
    const corrupt = new Uint8Array(region);
    // The first entry metric id lives right after the dictionary and the u32 entry count.
    let cursor = 2;
    const view = new DataView(corrupt.buffer);
    const dictionaryCount = view.getUint16(0, true);
    for (let index = 0; index < dictionaryCount; index += 1) {
      const nameLength = view.getUint16(cursor, true);
      cursor += 2 + nameLength;
    }
    cursor += 4;
    view.setUint16(cursor, 0, true);
    assert.throws(
      () => parseIndexRegion(corrupt, 0, corrupt.length, FORMAT_VERSION_V2),
      (error) => isRtdbError(error),
    );
  });
});

describe('engine format v2 round trip', () => {
  it('writes v2 segments without a .idx mirror and reads them back through a default engine', async () => {
    const dataDir = makeDataDir();
    const base = Date.UTC(2026, 11, 20, 8, 0, 0);
    const points = [];
    for (let index = 0; index < 200; index += 1) {
      points.push({
        metricName: 'station01.load',
        timestamp: base + index * 1000,
        value: index * 0.5,
        quality: index === 7 ? 0x40 : index === 150 ? 0x51 : 0,
      });
    }
    points.push({ metricName: 'station01.state', timestamp: base, value: 'on' });

    const writer = new RtdbEngine({
      dataDir,
      formatVersion: 2,
      blockTargetPoints: 4096,
      blockMinPoints: 64,
      flushIntervalMs: 60_000,
    });
    await writer.open();
    await writer.writeBatch('plant', points);
    await writer.close();

    const dayDirectory = join(dataDir, 'plant', '20261220');
    const names = readdirSync(dayDirectory);
    const segments = names.filter((name) => name.endsWith('.seg'));
    assert.equal(segments.length, 1);
    assert.equal(names.filter((name) => name.endsWith('.idx')).length, 0, 'v2 seals without .idx');
    const segmentBytes = readFileSync(join(dayDirectory, segments[0]));
    assert.equal(parseSegmentHeader(segmentBytes, 0).version, FORMAT_VERSION_V2);
    assert.equal(segmentBytes.length > 32, true);

    // A default (v1-configured) engine must read the v2 segment back exactly.
    const reader = new RtdbEngine({ dataDir });
    await reader.open();
    try {
      const load = await reader.queryRange('plant', 'station01.load', { start: base, end: base + 200_000 });
      assert.equal(load.points.length, 200);
      assert.equal(load.points[7].quality, 0x40);
      assert.equal(load.points[150].quality, 0x51);
      assert.equal(load.received, undefined, 'v2 omits the receive window by default');
      const state = await reader.queryRange('plant', 'station01.state', { start: base, end: base });
      assert.deepEqual(state.points, [{ timestamp: base, value: 'on' }]);

      // The v2 dense-quality fallback and flagged header must parse at the block level.
      let qualityBlocks = 0;
      const view = new Uint8Array(segmentBytes.buffer, segmentBytes.byteOffset, segmentBytes.byteLength);
      let cursor = 32;
      while (cursor + 41 <= view.length) {
        const block = tryParseBlockHeader(view, cursor, view.length);
        if (block === null) break;
        if ((block.flags & BLOCK_FLAG.qualityPresent) !== 0) qualityBlocks += 1;
        cursor += block.totalLength;
      }
      assert.ok(qualityBlocks >= 1);
    } finally {
      await reader.close();
    }

    const report = diagnoseDataRoot(dataDir);
    assert.equal(report.totals.corruptSegments, 0);
    assert.equal(report.totals.sealedSegments, 1);
    assert.equal(report.totals.unsealedSegments, 0);
    assert.ok(report.totals.indexRegionBytes > 0, 'the v2 index region lives inside the segment');
    assert.equal(report.totals.indexMirrorBytes, 0, 'v2 writes no .idx mirror');
    assert.ok(report.totals.qualityBlocks >= 1);
    assert.equal(report.totals.receivedTimeBlocks, 0);

    // Compaction dry-run must accept v2 segments and report the blocks without modifying anything.
    const summary = compactDatabase(dataDir, 'plant', { expire: false });
    assert.equal(summary.scannedDays, 1);
    assert.equal(summary.droppedBlocks, 0);
    assert.equal(existsSync(join(dayDirectory, `${segments[0].slice(0, -4)}.idx`)), false);
  });
});
