// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Cross-runtime error-code contract: `spec/http/errors.json` is the canonical catalog.
 *
 * Every core code must appear with the status in `ERROR_CODE_HTTP_STATUS`; every route-level code the
 * Node server can emit must appear with its actual status; and no catalog entry may be an orphan that
 * neither runtime produces. `planned[]` is documentation for future work and is ignored here.
 */

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

import { ERROR_CODE, ERROR_CODE_HTTP_STATUS } from '../packages/core/src/errors.ts';
import { SERVER_ERROR_CODE } from '../packages/server/src/http-error.ts';

const repositoryRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..');

interface ErrorCatalogEntry {
  code: string;
  httpStatus: number;
  layer: 'core' | 'server';
  meaning: string;
}

interface ErrorCatalog {
  codes: ErrorCatalogEntry[];
  planned?: { code: string; httpStatus: number; status: string; meaning: string }[];
}

const catalog = JSON.parse(
  readFileSync(join(repositoryRoot, 'spec', 'http', 'errors.json'), 'utf8'),
) as ErrorCatalog;

/** Route-level codes the Node server emits through `HttpFailure`, with their actual statuses. */
const SERVER_LAYER_HTTP_STATUS: Readonly<Record<string, number>> = {
  [SERVER_ERROR_CODE.RouteNotFound]: 404,
  [SERVER_ERROR_CODE.MethodNotAllowed]: 405,
  [SERVER_ERROR_CODE.Forbidden]: 403,
  [SERVER_ERROR_CODE.UserExists]: 409,
  [SERVER_ERROR_CODE.UserNotFound]: 404,
  [SERVER_ERROR_CODE.TokenNotFound]: 404,
};

const catalogByCode = new Map(catalog.codes.map((entry) => [entry.code, entry]));

describe('error code contract: spec/http/errors.json', () => {
  it('lists unique codes and keeps planned[] out of the active catalog', () => {
    assert.ok(catalog.codes.length > 0);
    assert.equal(catalogByCode.size, catalog.codes.length, 'duplicate code in codes[]');
    for (const planned of catalog.planned ?? []) {
      assert.equal(catalogByCode.has(planned.code), false, `planned code ${planned.code} must stay out of codes[]`);
    }
  });

  it('contains every core code with the ERROR_CODE_HTTP_STATUS status', () => {
    for (const [code, status] of Object.entries(ERROR_CODE_HTTP_STATUS)) {
      const entry = catalogByCode.get(code);
      assert.ok(entry, `core code ${code} is missing from spec/http/errors.json`);
      assert.equal(entry.layer, 'core', `core code ${code} must be tagged layer "core"`);
      assert.equal(entry.httpStatus, status, `core code ${code} status drifted`);
    }
  });

  it('contains every Node server-layer code with its actual status', () => {
    for (const [code, status] of Object.entries(SERVER_LAYER_HTTP_STATUS)) {
      const entry = catalogByCode.get(code);
      assert.ok(entry, `server code ${code} is missing from spec/http/errors.json`);
      assert.equal(entry.layer, 'server', `server code ${code} must be tagged layer "server"`);
      assert.equal(entry.httpStatus, status, `server code ${code} status drifted`);
    }
  });

  it('has no orphan codes that neither runtime produces', () => {
    const coreCodes = new Set<string>(Object.values(ERROR_CODE));
    const serverCodes = new Set<string>(Object.keys(SERVER_LAYER_HTTP_STATUS));
    for (const entry of catalog.codes) {
      assert.ok(
        coreCodes.has(entry.code) || serverCodes.has(entry.code),
        `catalog code ${entry.code} is produced by neither runtime`,
      );
      const expectedLayer = coreCodes.has(entry.code) ? 'core' : 'server';
      assert.equal(entry.layer, expectedLayer, `catalog code ${entry.code} has a mismatched layer`);
    }
  });
});
