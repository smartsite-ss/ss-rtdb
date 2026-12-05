<!--
  Copyright (c) 2025 Smart Site Team
  SPDX-License-Identifier: Apache-2.0
  https://smartsite.top/
  Contact: zkxxa@qq.com, zcwebms@gmail.com
-->

<script setup lang="ts">
/**
 * Header language picker shared by the sign-in page and the workspace top bar.
 *
 * The trigger shows the active locale badge; clicking it opens a scrollable listbox with every
 * supported locale (`LOCALE_OPTIONS` in `../i18n`), each row rendered as a code badge plus the locale's
 * endonym so an operator who cannot read the current UI can still find their own language.
 *
 * The popup closes on selection, on an outside pointer press and on Escape (focus returns to the
 * trigger), and it is purely local: choosing a locale only writes `localStorage` via `setLocale`.
 */

import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { LOCALE_OPTIONS, activeLocaleOption, setLocale, t } from '../i18n';
import type { AdminLocale } from '../i18n';

const open = ref(false);
const root = ref<HTMLElement | null>(null);
const trigger = ref<HTMLButtonElement | null>(null);

const current = computed(() => activeLocaleOption());

function choose(locale: AdminLocale): void {
  setLocale(locale);
  open.value = false;
  trigger.value?.focus();
}

function toggle(): void {
  open.value = !open.value;
}

function onPointerDown(event: PointerEvent): void {
  if (!open.value) return;
  const target = event.target as Node | null;
  if (target !== null && root.value?.contains(target) === true) return;
  open.value = false;
}

function onKeyDown(event: KeyboardEvent): void {
  if (event.key !== 'Escape' || !open.value) return;
  open.value = false;
  trigger.value?.focus();
}

onMounted(() => {
  document.addEventListener('pointerdown', onPointerDown);
  document.addEventListener('keydown', onKeyDown);
});

onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', onPointerDown);
  document.removeEventListener('keydown', onKeyDown);
});
</script>

<template>
  <div ref="root" class="locale-picker">
    <button
      ref="trigger"
      type="button"
      class="small locale-trigger"
      :title="t('app.locale.menuTitle')"
      :aria-label="t('app.locale.menuTitle')"
      aria-haspopup="listbox"
      :aria-expanded="open"
      @click="toggle"
    >
      <span>{{ current.code }}</span>
      <svg class="locale-caret" viewBox="0 0 10 6" aria-hidden="true">
        <path d="M1 1l4 4 4-4" />
      </svg>
    </button>

    <div v-if="open" class="locale-menu" role="listbox" :aria-label="t('app.locale.menuTitle')">
      <button
        v-for="option in LOCALE_OPTIONS"
        :key="option.locale"
        type="button"
        class="locale-option"
        :class="{ active: option.locale === current.locale }"
        role="option"
        :aria-selected="option.locale === current.locale"
        @click="choose(option.locale)"
      >
        <span class="locale-code">{{ option.code }}</span>
        <span class="locale-name">{{ option.label }}</span>
      </button>
    </div>
  </div>
</template>

<style scoped>
.locale-picker {
  position: relative;
  display: inline-flex;
}

.locale-trigger {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  letter-spacing: 0.4px;
}

.locale-caret {
  width: 9px;
  height: 6px;
  fill: none;
  stroke: currentColor;
  stroke-width: 1.4;
  stroke-linecap: round;
  stroke-linejoin: round;
  opacity: 0.65;
}

.locale-menu {
  position: absolute;
  top: calc(100% + 6px);
  right: 0;
  z-index: 60;
  width: 232px;
  max-height: min(70vh, 480px);
  padding: 6px;
  overflow-y: auto;
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: 10px;
  box-shadow: 0 12px 32px rgba(16, 24, 40, 0.18);
}

.locale-option {
  display: flex;
  align-items: center;
  gap: 10px;
  width: 100%;
  height: 34px;
  padding: 0 10px;
  color: var(--text);
  background: transparent;
  border: 0;
  border-radius: 6px;
  font-size: 13px;
  text-align: left;
}

.locale-option:hover:not(:disabled) {
  color: var(--text);
  background: var(--surface-muted);
  border-color: transparent;
}

.locale-option.active {
  background: var(--primary-tint);
  box-shadow: inset 3px 0 0 var(--primary);
}

.locale-code {
  flex: 0 0 auto;
  min-width: 30px;
  padding: 1px 5px;
  color: var(--text-secondary);
  border: 1px solid var(--border-strong);
  border-radius: 4px;
  font-family: var(--mono);
  font-size: 10px;
  line-height: 14px;
  letter-spacing: 0.6px;
  text-align: center;
}

.locale-option.active .locale-code {
  color: #ffffff;
  background: var(--primary);
  border-color: var(--primary);
}

.locale-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  /* Arabic / other RTL endonyms are laid out as their own run instead of being reordered inside the LTR row */
  unicode-bidi: plaintext;
}
</style>
