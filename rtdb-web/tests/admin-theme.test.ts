// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * DOM stubs let the browser-only theme module run under node:test without adding jsdom or
 * other third-party test dependencies.
 */

import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

type ThemeListener = () => void;

const storage = new Map<string, string>();
const dataset: Record<string, string> = {};
const mediaListeners: ThemeListener[] = [];
let prefersDark = false;

Object.assign(globalThis, {
  window: {
    localStorage: {
      getItem(key: string): string | null {
        return storage.get(key) ?? null;
      },
      setItem(key: string, value: string): void {
        storage.set(key, value);
      },
    },
    matchMedia(): { matches: boolean; addEventListener(type: string, listener: ThemeListener): void } {
      return {
        get matches(): boolean {
          return prefersDark;
        },
        addEventListener(_type: string, listener: ThemeListener): void {
          mediaListeners.push(listener);
        },
      };
    },
  },
  document: {
    documentElement: { dataset },
    // Vue's runtime-dom probes for a template container as soon as `document` exists.
    createElement(): { innerHTML: string; content: { firstChild: null } } {
      return { innerHTML: '', content: { firstChild: null } };
    },
  },
});

const { THEME_OPTIONS, activeThemeOption, adminTheme, setTheme } = await import('../src/theme.ts');

describe('admin: theme switcher', () => {
  it('defaults to dark on a fresh browser profile', () => {
    assert.equal(adminTheme.value, 'dark');
    assert.equal(dataset.theme, 'dark');
  });

  it('lists all five picker options in display order', () => {
    assert.deepEqual(
      THEME_OPTIONS.map((option) => option.theme),
      ['system', 'light', 'dark', 'classic', 'enterprise-blue'],
    );
    assert.ok(THEME_OPTIONS.every((option) => option.labelKey.startsWith('theme.')));
  });

  it('persists a fixed theme and writes it to the document root', () => {
    setTheme('dark');
    assert.equal(adminTheme.value, 'dark');
    assert.equal(storage.get('rtdbAdminTheme'), 'dark');
    assert.equal(dataset.theme, 'dark');
    assert.equal(activeThemeOption().theme, 'dark');
  });

  it('resolves the system preference and keeps following OS changes', () => {
    setTheme('system');
    assert.equal(dataset.theme, 'light');

    prefersDark = true;
    for (const listener of mediaListeners) listener();
    assert.equal(dataset.theme, 'dark');

    setTheme('classic');
    prefersDark = false;
    for (const listener of mediaListeners) listener();
    assert.equal(dataset.theme, 'classic');
  });
});
