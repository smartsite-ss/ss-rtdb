// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

/**
 * Minimal dependency-free i18n for the rtdb-admin console (AGENTS.md §4 rule 12).
 *
 * English is the default locale and Chinese is the mandatory second one; the operator's choice is
 * persisted in `localStorage` so a reload keeps it. `t()` reads the reactive locale, which makes every
 * template that calls it re-render on a language switch without any extra plumbing.
 *
 * Keys are typed (`MessageKey`), so a key that exists only in one dictionary is a compile error; at
 * runtime a missing translation still degrades gracefully to English and finally to the key itself.
 */

import { ref } from 'vue';
import type { Ref } from 'vue';
import { en } from './locales/en';
import { zh } from './locales/zh';
import { zhTW } from './locales/zh-TW';
import { ja } from './locales/ja';
import { ko } from './locales/ko';
import { th } from './locales/th';
import { de } from './locales/de';
import { fr } from './locales/fr';
import { ru } from './locales/ru';
import { ptBR } from './locales/pt-BR';
import { id } from './locales/id';
import { vi } from './locales/vi';
import { esMX } from './locales/es-MX';
import { tr } from './locales/tr';
import type { MessageKey } from './locales/en';

export type AdminLocale =
  | 'en'
  | 'zh'
  | 'zh-TW'
  | 'ja'
  | 'ko'
  | 'th'
  | 'de'
  | 'fr'
  | 'ru'
  | 'pt-BR'
  | 'id'
  | 'vi'
  | 'es-MX'
  | 'tr';

/** Interpolation values; `{placeholder}` segments in a message are replaced by `String(value)` */
export type MessageParams = Record<string, string | number>;

/** Metadata of one locale, used by the header language picker and the `<html lang>` sync */
export interface LocaleOption {
  locale: AdminLocale;
  /** Short badge shown in the picker (CN, EN, TW, …) */
  code: string;
  /** Endonym shown next to the badge */
  label: string;
  /** BCP 47 tag written to `document.documentElement.lang` */
  htmlLang: string;
}

/** Order mirrors the picker menu: Chinese first, then English, then the rest */
export const LOCALE_OPTIONS: readonly LocaleOption[] = [
  { locale: 'zh', code: 'CN', label: '简体中文', htmlLang: 'zh-CN' },
  { locale: 'en', code: 'EN', label: 'English', htmlLang: 'en' },
  { locale: 'zh-TW', code: 'TW', label: '繁體中文', htmlLang: 'zh-TW' },
  { locale: 'ja', code: 'JP', label: '日本語', htmlLang: 'ja' },
  { locale: 'ko', code: 'KR', label: '한국어', htmlLang: 'ko' },
  { locale: 'th', code: 'TH', label: 'ไทย', htmlLang: 'th' },
  { locale: 'de', code: 'DE', label: 'Deutsch', htmlLang: 'de' },
  { locale: 'fr', code: 'FR', label: 'Français', htmlLang: 'fr' },
  { locale: 'ru', code: 'RU', label: 'Русский', htmlLang: 'ru' },
  { locale: 'pt-BR', code: 'PT', label: 'Português (Brasil)', htmlLang: 'pt-BR' },
  { locale: 'id', code: 'ID', label: 'Bahasa Indonesia', htmlLang: 'id' },
  { locale: 'vi', code: 'VN', label: 'Tiếng Việt', htmlLang: 'vi' },
  { locale: 'es-MX', code: 'ES', label: 'Español (México)', htmlLang: 'es-MX' },
  { locale: 'tr', code: 'TR', label: 'Türkçe', htmlLang: 'tr' },
];

const LOCALE_STORAGE_KEY = 'rtdbAdminLocale';

const DICTIONARIES: Record<AdminLocale, Record<MessageKey, string>> = {
  en,
  zh,
  'zh-TW': zhTW,
  ja,
  ko,
  th,
  de,
  fr,
  ru,
  'pt-BR': ptBR,
  id,
  vi,
  'es-MX': esMX,
  tr,
};

function isAdminLocale(value: string | null): value is AdminLocale {
  return LOCALE_OPTIONS.some((option) => option.locale === value);
}

function readStoredLocale(): AdminLocale {
  const stored = window.localStorage.getItem(LOCALE_STORAGE_KEY);
  return isAdminLocale(stored) ? stored : 'en';
}

/** Current locale; exported as a ref so components can react to it if they need to */
export const adminLocale: Ref<AdminLocale> = ref(readStoredLocale());

/** Resolution order: stored choice → English (also keeps a stale `localStorage` value harmless) */
function currentOption(): LocaleOption {
  return LOCALE_OPTIONS.find((option) => option.locale === adminLocale.value) ?? LOCALE_OPTIONS[1];
}

/** Keep `<html lang>` and the document title in sync with the chosen locale */
function applyDocumentLanguage(): void {
  document.documentElement.lang = currentOption().htmlLang;
  document.title = t('app.documentTitle');
}

export function setLocale(locale: AdminLocale): void {
  adminLocale.value = locale;
  window.localStorage.setItem(LOCALE_STORAGE_KEY, locale);
  applyDocumentLanguage();
}

/** Metadata of the active locale (badge, endonym, html lang) for the header picker */
export function activeLocaleOption(): LocaleOption {
  return currentOption();
}

/**
 * Translate a key. `params` fills `{placeholder}` segments; unknown placeholders are left untouched so a
 * malformed message is visible instead of silently swallowed.
 */
export function t(key: MessageKey, params?: MessageParams): string {
  const template = DICTIONARIES[adminLocale.value][key] ?? en[key] ?? key;
  if (params === undefined) return template;
  return template.replace(/\{(\w+)\}/g, (match, name: string) => {
    const value = params[name];
    return value === undefined ? match : String(value);
  });
}

applyDocumentLanguage();
