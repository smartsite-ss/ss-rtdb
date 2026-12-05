<!--
  Copyright (c) 2025 Smart Site Team
  SPDX-License-Identifier: Apache-2.0
  https://smartsite.top/
  Contact: zkxxa@qq.com, zcwebms@gmail.com
-->

<script setup lang="ts">
/**
 * Header theme picker, mirroring the Smart Scada palette switcher.
 *
 * The trigger is a palette icon; the popup lists every theme (`THEME_OPTIONS` in `../theme`) as a colour
 * swatch plus its localized name, with a check mark on the active row. Choosing a row applies the tokens
 * immediately and persists the preference; picking "Follow system" resolves to light or dark and keeps
 * tracking OS changes.
 *
 * Like the language popup, it closes on selection, on an outside pointer press and on Escape (focus
 * returns to the trigger).
 */

import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { THEME_OPTIONS, activeThemeOption, setTheme } from '../theme';
import type { AdminTheme } from '../theme';
import { t } from '../i18n';

const open = ref(false);
const root = ref<HTMLElement | null>(null);
const trigger = ref<HTMLButtonElement | null>(null);

const current = computed(() => activeThemeOption());

function choose(theme: AdminTheme): void {
  setTheme(theme);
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
  <div ref="root" class="theme-picker">
    <button
      ref="trigger"
      type="button"
      class="small theme-trigger"
      :title="t('theme.menuTitle')"
      :aria-label="t('theme.menuTitle')"
      aria-haspopup="menu"
      :aria-expanded="open"
      @click="toggle"
    >
      <svg class="theme-trigger-icon" viewBox="0 0 24 24" aria-hidden="true">
        <path
          d="M12 3a9 9 0 1 0 0 18h1.8a2.2 2.2 0 0 0 0-4.4h-1.3a2.6 2.6 0 0 1 0-5.2H16a5 5 0 0 0 5-5c0-1.9-2.7-3.4-6-3.4Z"
        />
        <circle cx="7.6" cy="11.6" r="1" />
        <circle cx="9.6" cy="7.6" r="1" />
        <circle cx="14" cy="7" r="1" />
      </svg>
      <span class="theme-trigger-label">{{ t(current.labelKey) }}</span>
      <svg class="theme-caret" viewBox="0 0 10 6" aria-hidden="true">
        <path d="M1 1l4 4 4-4" />
      </svg>
    </button>

    <div v-if="open" class="theme-menu" role="menu" :aria-label="t('theme.menuTitle')">
      <button
        v-for="option in THEME_OPTIONS"
        :key="option.theme"
        type="button"
        class="theme-option"
        :class="{ active: option.theme === current.theme }"
        role="menuitemradio"
        :aria-checked="option.theme === current.theme"
        @click="choose(option.theme)"
      >
        <span class="theme-swatch" :style="{ background: option.swatch }" aria-hidden="true"></span>
        <span class="theme-label">{{ t(option.labelKey) }}</span>
        <svg v-if="option.theme === current.theme" class="theme-check" viewBox="0 0 24 24" aria-hidden="true">
          <polyline points="20 6 9 17 4 12" />
        </svg>
      </button>
    </div>
  </div>
</template>

<style scoped>
.theme-picker {
  position: relative;
  display: inline-flex;
}

.theme-trigger {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 0 10px;
}

.theme-trigger-icon {
  width: 16px;
  height: 16px;
  fill: none;
  stroke: currentColor;
  stroke-width: 1.6;
  stroke-linecap: round;
  stroke-linejoin: round;
  opacity: 0.85;
}

.theme-trigger-label {
  max-width: 104px;
  overflow: hidden;
  font-size: 12.5px;
  font-weight: 600;
  line-height: 1;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.theme-caret {
  width: 9px;
  height: 6px;
  fill: none;
  stroke: currentColor;
  stroke-width: 1.4;
  stroke-linecap: round;
  stroke-linejoin: round;
  opacity: 0.65;
}

.theme-menu {
  position: absolute;
  top: calc(100% + 6px);
  right: 0;
  z-index: 60;
  width: 208px;
  padding: 6px;
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: 10px;
  box-shadow: 0 12px 32px rgba(16, 24, 40, 0.18);
}

.theme-option {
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

.theme-option:hover:not(:disabled) {
  color: var(--text);
  background: var(--surface-muted);
  border-color: transparent;
}

.theme-option.active {
  background: var(--primary-tint);
  box-shadow: inset 3px 0 0 var(--primary);
}

.theme-swatch {
  flex: 0 0 auto;
  width: 16px;
  height: 16px;
  border: 1px solid var(--border-strong);
  border-radius: 50%;
}

.theme-label {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.theme-check {
  flex: 0 0 auto;
  width: 14px;
  height: 14px;
  fill: none;
  stroke: var(--primary);
  stroke-width: 2.4;
  stroke-linecap: round;
  stroke-linejoin: round;
}

/* Keep the header compact on phones: the palette icon and tooltip carry the meaning */
@media (max-width: 560px) {
  .theme-trigger-label {
    display: none;
  }
}
</style>
