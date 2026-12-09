// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Build identity of the running server (`GET /api/v1/status` → `build`, `GET /health` → `version`).
 *
 * The source tree only knows the product version. A release package ships a `VERSION.json` next to its
 * start scripts ({ version, tag, builtAt }), so the same code reports the release tag and its build
 * timestamp once it runs from an unpacked package. `RTDB_BUILD_VERSION` / `RTDB_BUILD_DATE` win over the
 * file, which lets a service unit or container inject the identity when the package layout is custom.
 */

import { existsSync, readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

/** Product version of the source tree; a release package reports its tag instead. */
export const PRODUCT_VERSION = '0.1.0';

/** `build.backend` value of this runtime (the Go backend reports `go`). */
export const RUNTIME_BACKEND = 'node';

/** Build block of `GET /api/v1/status` (cross-runtime shape, see spec/http/status.schema.json). */
export interface BuildInfo {
  backend: string;
  version: string;
  builtAt: string | null;
}

interface VersionFile {
  version?: unknown;
  builtAt?: unknown;
}

const VERSION_FILE_NAME = 'VERSION.json';
/** Upper bound of the parent walk that looks for a packaged VERSION.json. */
const MAX_PARENT_LOOKUPS = 8;

function readVersionFile(path: string): VersionFile | null {
  if (!existsSync(path)) return null;
  try {
    const parsed = JSON.parse(readFileSync(path, 'utf8')) as unknown;
    if (typeof parsed !== 'object' || parsed === null) return null;
    return parsed as VersionFile;
  } catch {
    return null;
  }
}

/** Candidate locations: the working directory first, then every parent of this module. */
function versionFileCandidates(): string[] {
  const candidates: string[] = [resolve(process.cwd(), VERSION_FILE_NAME)];
  let directory = dirname(fileURLToPath(import.meta.url));
  for (let depth = 0; depth < MAX_PARENT_LOOKUPS; depth += 1) {
    candidates.push(join(directory, VERSION_FILE_NAME));
    const parent = dirname(directory);
    if (parent === directory) break;
    directory = parent;
  }
  return candidates;
}

function detectVersionFile(): VersionFile | null {
  for (const candidate of versionFileCandidates()) {
    const file = readVersionFile(candidate);
    if (file !== null) return file;
  }
  return null;
}

function asTrimmedString(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

const detectedVersionFile = detectVersionFile();

/** Release tag of the package (for example `v0.2.2`), or the product version for a source-tree run. */
export const RELEASE_VERSION =
  asTrimmedString(process.env.RTDB_BUILD_VERSION) ||
  asTrimmedString(detectedVersionFile?.version) ||
  PRODUCT_VERSION;

/** ISO-8601 build timestamp of the package; `null` when the run has no packaged VERSION.json. */
export const BUILD_DATE =
  asTrimmedString(process.env.RTDB_BUILD_DATE) || asTrimmedString(detectedVersionFile?.builtAt) || null;

/** Version reported by `GET /health`, `GET /ping` (`X-Rtdb-Version`) and the API reference. */
export const SERVER_VERSION = RELEASE_VERSION.replace(/^v/i, '');

/** Build block of `GET /api/v1/status`. */
export function resolveBuildInfo(): BuildInfo {
  return { backend: RUNTIME_BACKEND, version: RELEASE_VERSION, builtAt: BUILD_DATE };
}
