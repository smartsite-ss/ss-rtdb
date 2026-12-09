// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * The console shows the backend / version / release date of whichever runtime answers `GET /api/v1/status`.
 * These helpers keep the mapping and the timestamp parsing out of the components so both the top-bar badge
 * and the status page stay consistent.
 */

import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { backendDisplayName, buildDateMillis } from '../src/build-info.ts';

describe('build info: backend display names', () => {
  it('maps the two runtimes to their product names', () => {
    assert.equal(backendDisplayName('node'), 'Node.js');
    assert.equal(backendDisplayName('go'), 'Go');
  });

  it('is case- and whitespace-insensitive', () => {
    assert.equal(backendDisplayName(' GO '), 'Go');
    assert.equal(backendDisplayName('Node'), 'Node.js');
  });

  it('echoes an unknown runtime instead of hiding it', () => {
    assert.equal(backendDisplayName('rust'), 'rust');
  });

  it('returns an empty string when the server reports nothing', () => {
    assert.equal(backendDisplayName(undefined), '');
    assert.equal(backendDisplayName(null), '');
    assert.equal(backendDisplayName('   '), '');
  });
});

describe('build info: release date parsing', () => {
  it('parses an ISO-8601 timestamp', () => {
    assert.equal(buildDateMillis('2026-12-09T14:16:43.610Z'), Date.parse('2026-12-09T14:16:43.610Z'));
  });

  it('treats missing or unparsable values as unknown', () => {
    assert.equal(buildDateMillis(null), null);
    assert.equal(buildDateMillis(undefined), null);
    assert.equal(buildDateMillis(''), null);
    assert.equal(buildDateMillis('not-a-date'), null);
  });
});
