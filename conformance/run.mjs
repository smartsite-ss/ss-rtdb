// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Cross-runtime conformance runner (conformance/README.md §3): executes the Node half and the Go
// half of every registered case and fails when either side fails. Case files live next to this
// script (`format/cases.json`); the per-runtime commands come from the same catalog.

import { spawnSync } from 'node:child_process';
import { existsSync, readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const repoRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const catalog = JSON.parse(readFileSync(join(repoRoot, 'conformance', 'format', 'cases.json'), 'utf8'));

function runStep(label, command, cwd) {
  process.stdout.write(`[conformance] ${label}: ${command}\n`);
  const result = spawnSync(command, {
    cwd,
    shell: true,
    stdio: ['ignore', 'pipe', 'pipe'],
    encoding: 'utf8',
  });
  const output = `${result.stdout ?? ''}${result.stderr ?? ''}`.trim();
  if (output.length > 0) {
    process.stdout.write(output.split('\n').slice(-30).join('\n') + '\n');
  }
  return result.status === 0;
}

const steps = [
  {
    label: 'node',
    command: catalog.runners.node,
    cwd: repoRoot,
  },
  {
    label: 'go',
    command: catalog.runners.go,
    cwd: repoRoot,
  },
];

let failures = 0;
for (const step of steps) {
  const ok = runStep(step.label, step.command, step.cwd);
  if (!ok) failures++;
  process.stdout.write(`[conformance] ${step.label}: ${ok ? 'PASS' : 'FAIL'}\n`);
}

const missing = catalog.cases
  .filter((entry) => !existsSync(join(repoRoot, entry.fixture)))
  .map((entry) => `${entry.id} -> ${entry.fixture}`);
if (missing.length > 0) {
  process.stderr.write(`[conformance] missing fixtures: ${missing.join(', ')}\n`);
  failures++;
}
process.stdout.write(`[conformance] ${catalog.cases.length} case(s), ${failures} failing half/halves\n`);
process.exit(failures === 0 ? 0 : 1);
