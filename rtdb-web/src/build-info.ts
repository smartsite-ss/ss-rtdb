// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Presentation helpers for the runtime identity reported by `GET /api/v1/status` (`build`).
 *
 * Both backends serve the same JSON, so the console only has to map the backend identifier to a display
 * name and turn the ISO-8601 build timestamp into a local date. Servers built before the `build` block
 * landed return no value here; the callers fall back to the "not yet" message.
 */

/** Backend display names; these are product names and stay untranslated in every locale. */
const BACKEND_DISPLAY_NAMES: Record<string, string> = {
  node: 'Node.js',
  go: 'Go',
};

/** `go` → `Go`, `node` → `Node.js`, anything else echoed back unchanged (unknown future runtime). */
export function backendDisplayName(backend: string | null | undefined): string {
  if (typeof backend !== 'string') return '';
  const normalized = backend.trim();
  if (normalized.length === 0) return '';
  return BACKEND_DISPLAY_NAMES[normalized.toLowerCase()] ?? normalized;
}

/** Epoch milliseconds of an ISO-8601 build timestamp, or `null` when absent / unparsable. */
export function buildDateMillis(builtAt: string | null | undefined): number | null {
  if (typeof builtAt !== 'string') return null;
  const trimmed = builtAt.trim();
  if (trimmed.length === 0) return null;
  const parsed = Date.parse(trimmed);
  return Number.isNaN(parsed) ? null : parsed;
}
