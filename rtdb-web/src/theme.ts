// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Minimal dependency-free theme switcher for the rtdb-admin console.
 *
 * Mirrors the Smart Scada picker: the operator chooses Light, Dark, Classic, Enterprise Blue, or lets the
 * console follow the operating-system preference. The choice is persisted in `localStorage`; the theme
 * actually applied is written as `data-theme` on `<html>`, where `styles.css` overrides the design tokens.
 *
 * Dark is the default for a fresh browser profile. `system` is a preference, not an attribute: it
 * resolves to `light` or `dark` through `prefers-color-scheme` and keeps tracking OS changes until the
 * operator picks a fixed theme.
 */

import { ref } from 'vue';
import type { Ref } from 'vue';
import type { MessageKey } from './locales/en';

/** Stored preference; `system` follows the OS, every other value is applied verbatim */
export type AdminTheme = 'system' | 'light' | 'dark' | 'classic' | 'enterprise-blue';

/** Theme actually written to `data-theme` (`system` never reaches the DOM) */
export type ResolvedTheme = Exclude<AdminTheme, 'system'>;

/** Metadata of one theme, used by the header theme picker */
export interface ThemeOption {
  theme: AdminTheme;
  /** Representative colour rendered as the menu swatch */
  swatch: string;
  /** Dictionary key of the visible label */
  labelKey: MessageKey;
}

/** Picker order: the automatic choice first, then the fixed skins */
export const THEME_OPTIONS: readonly ThemeOption[] = [
  { theme: 'system', swatch: 'linear-gradient(135deg, #f5f6f8 50%, #14181e 50%)', labelKey: 'theme.system' },
  { theme: 'light', swatch: '#f5f6f8', labelKey: 'theme.light' },
  { theme: 'dark', swatch: '#14181e', labelKey: 'theme.dark' },
  { theme: 'classic', swatch: '#2196f3', labelKey: 'theme.classic' },
  { theme: 'enterprise-blue', swatch: '#1976d2', labelKey: 'theme.enterpriseBlue' },
];

const THEME_STORAGE_KEY = 'rtdbAdminTheme';

function isAdminTheme(value: string | null): value is AdminTheme {
  return THEME_OPTIONS.some((option) => option.theme === value);
}

/** Stored preference, or `dark` on a fresh browser profile */
function readStoredTheme(): AdminTheme {
  const stored = window.localStorage.getItem(THEME_STORAGE_KEY);
  return isAdminTheme(stored) ? stored : 'dark';
}

/** Current preference; exported as a ref so components can react to it if they need to */
export const adminTheme: Ref<AdminTheme> = ref(readStoredTheme());

const darkQuery = window.matchMedia('(prefers-color-scheme: dark)');

/** Preference → concrete skin; `system` consults the OS at the moment of the call */
function resolveTheme(): ResolvedTheme {
  if (adminTheme.value !== 'system') return adminTheme.value;
  return darkQuery.matches ? 'dark' : 'light';
}

/** Apply the resolved skin to `<html>` so `styles.css` picks the matching token overrides */
function applyTheme(): void {
  document.documentElement.dataset.theme = resolveTheme();
}

export function setTheme(theme: AdminTheme): void {
  adminTheme.value = theme;
  window.localStorage.setItem(THEME_STORAGE_KEY, theme);
  applyTheme();
}

/** Metadata of the active preference for the header picker */
export function activeThemeOption(): ThemeOption {
  return THEME_OPTIONS.find((option) => option.theme === adminTheme.value) ?? THEME_OPTIONS[0];
}

/** Follow OS changes while the preference is `system`; fixed skins ignore the media query */
darkQuery.addEventListener('change', () => {
  if (adminTheme.value === 'system') applyTheme();
});

applyTheme();
