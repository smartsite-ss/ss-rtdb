// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Keep the shared `/api/docs` metadata document in sync between the two runtimes.
 *
 * The canonical document lives in `packages/server/src/api-docs.json`; the Go runtime embeds an exact
 * copy (`rtdb-go/rtdbserver/server/apidocs.json`) and renders it with its own code. Only the metadata is
 * shared: rendering and the OpenAPI builder stay in each runtime.
 *
 * Usage (from `rtdb-node/`):
 *   - `node scripts/sync-api-docs-json.ts`           copy the canonical document to the Go tree
 *   - `node scripts/sync-api-docs-json.ts --check`   verify both copies are byte-identical (CI)
 */

import { readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const scriptDirectory = dirname(fileURLToPath(import.meta.url));
const repositoryRoot = resolve(scriptDirectory, '..', '..');
const canonicalPath = join(repositoryRoot, 'rtdb-node', 'packages', 'server', 'src', 'api-docs.json');
const goCopyPath = join(repositoryRoot, 'rtdb-go', 'rtdbserver', 'server', 'apidocs.json');

interface ApiDocDocumentShape {
  families: unknown[];
  groups: unknown[];
  endpoints: unknown[];
  unsupported: unknown[];
}

function main(): number {
  const canonical = readFileSync(canonicalPath);

  // Reject a malformed canonical document before it can reach either runtime.
  const document = JSON.parse(canonical.toString('utf8')) as Partial<ApiDocDocumentShape>;
  for (const key of ['families', 'groups', 'endpoints', 'unsupported'] as const) {
    if (!Array.isArray(document[key])) {
      console.error(`sync-api-docs: ${canonicalPath} has no "${key}" array`);
      return 1;
    }
  }

  if (process.argv.includes('--check')) {
    let goCopy: Buffer;
    try {
      goCopy = readFileSync(goCopyPath);
    } catch {
      console.error(`sync-api-docs: missing Go copy ${goCopyPath} (run npm run sync:api-docs)`);
      return 1;
    }
    if (!goCopy.equals(canonical)) {
      console.error(`sync-api-docs: ${goCopyPath} differs from ${canonicalPath} (run npm run sync:api-docs)`);
      return 1;
    }
    console.log('sync-api-docs: Go copy matches the canonical JSON.');
    return 0;
  }

  writeFileSync(goCopyPath, canonical);
  console.log(`sync-api-docs: copied canonical JSON to ${goCopyPath}`);
  return 0;
}

try {
  process.exitCode = main();
} catch (error) {
  console.error(`sync-api-docs: ${error instanceof Error ? error.message : String(error)}`);
  process.exitCode = 1;
}
