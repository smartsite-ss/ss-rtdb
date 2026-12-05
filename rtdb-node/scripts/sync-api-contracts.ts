// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Keep the shared API contract documents in sync between the canonical spec tree and both runtimes.
 *
 * The canonical documents live in `spec/api/`; each runtime keeps a byte-identical local copy because
 * `//go:embed` can only reach files inside the Go package directory and Node's JSON module import needs
 * a path inside the released package:
 *   - `spec/api/api-docs.json` -> `rtdb-node/packages/server/src/api-docs.json`
 *                             and `rtdb-go/rtdbserver/server/apidocs.json`
 *   - `spec/api/metrics.json`  -> `rtdb-node/packages/server/src/metrics.json`
 *                             and `rtdb-go/rtdbserver/server/metrics.json`
 *
 * Usage (from `rtdb-node/`):
 *   - `node scripts/sync-api-contracts.ts`           rewrite every runtime copy from `spec/api/`
 *   - `node scripts/sync-api-contracts.ts --check`   verify all copies are byte-identical (CI)
 */

import { readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const scriptDirectory = dirname(fileURLToPath(import.meta.url));
const repositoryRoot = resolve(scriptDirectory, '..', '..');

interface Contract {
  /** File name inside `spec/api/`. */
  name: string;
  /** Top-level array key the canonical document must expose. */
  key: string;
  /** Runtime-local copies, relative to the repository root. */
  copies: string[];
}

const CONTRACTS: Contract[] = [
  {
    name: 'api-docs.json',
    key: 'families',
    copies: [
      join('rtdb-node', 'packages', 'server', 'src', 'api-docs.json'),
      join('rtdb-go', 'rtdbserver', 'server', 'apidocs.json'),
    ],
  },
  {
    name: 'metrics.json',
    key: 'metrics',
    copies: [
      join('rtdb-node', 'packages', 'server', 'src', 'metrics.json'),
      join('rtdb-go', 'rtdbserver', 'server', 'metrics.json'),
    ],
  },
];

const checkOnly = process.argv.includes('--check');

// Reject a malformed canonical document before it can reach either runtime.
function validate(contract: Contract, canonical: Buffer): boolean {
  let document: Record<string, unknown>;
  try {
    document = JSON.parse(canonical.toString('utf8')) as Record<string, unknown>;
  } catch (error) {
    console.error(`sync-api-contracts: spec/api/${contract.name} is not valid JSON: ${error instanceof Error ? error.message : String(error)}`);
    return false;
  }
  if (!Array.isArray(document[contract.key])) {
    console.error(`sync-api-contracts: spec/api/${contract.name} has no "${contract.key}" array`);
    return false;
  }
  return true;
}

function main(): number {
  let failed = false;

  for (const contract of CONTRACTS) {
    const canonicalPath = join(repositoryRoot, 'spec', 'api', contract.name);
    const canonical = readFileSync(canonicalPath);
    if (!validate(contract, canonical)) {
      failed = true;
      continue;
    }

    for (const relativeCopy of contract.copies) {
      const copyPath = join(repositoryRoot, relativeCopy);

      if (!checkOnly) {
        writeFileSync(copyPath, canonical);
        console.log(`sync-api-contracts: copied spec/api/${contract.name} to ${relativeCopy}`);
        continue;
      }

      const state = compare(copyPath, canonical);
      if (state === 'missing') {
        console.error(`sync-api-contracts: missing ${relativeCopy} (run npm run sync:api-contracts)`);
        failed = true;
        continue;
      }
      if (state === 'drift') {
        console.error(`sync-api-contracts: ${relativeCopy} differs from spec/api/${contract.name} (run npm run sync:api-contracts)`);
        failed = true;
        continue;
      }
      console.log(`sync-api-contracts: ${relativeCopy} matches spec/api/${contract.name}`);
    }
  }

  return failed ? 1 : 0;
}

type CopyState = 'match' | 'missing' | 'drift';

function compare(copyPath: string, canonical: Buffer): CopyState {
  let copy: Buffer;
  try {
    copy = readFileSync(copyPath);
  } catch {
    return 'missing';
  }
  return copy.equals(canonical) ? 'match' : 'drift';
}

try {
  process.exitCode = main();
} catch (error) {
  console.error(`sync-api-contracts: ${error instanceof Error ? error.message : String(error)}`);
  process.exitCode = 1;
}
