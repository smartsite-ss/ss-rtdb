<!--
  Copyright (c) 2025 Smart Site Team
  SPDX-License-Identifier: Apache-2.0
  https://smartsite.top/
  Contact: zkxxa@qq.com, zcwebms@gmail.com
-->

# Project rules (ss-rtdb)

These rules apply to every change made in this repository and are read by AI-assisted tooling
(including the commit-message generator). The authoritative, full rule set lives in
[AGENTS.md](../../AGENTS.md); this file only restates the ones that affect generated text.

## Commit messages and review text

- Commit titles, commit bodies, and pull-request / merge-request descriptions must be written in
  **English only**. Never mix Chinese and English, and never fall back to Chinese because the code
  comments or the chat are in Chinese.
- Follow the conventional type prefix: `feat(scope): …`, `fix(scope): …`, `refactor(scope): …`,
  `perf(scope): …`, `test(scope): …`, `docs: …`, `build: …`, `chore: …`.
- Keep the title under ~70 characters and in the imperative mood (`add`, `fix`, `rename` — not
  `added` / `adds`). Put details and rationale in the body, wrapped at 72–100 columns.
- Do not add `Signed-off-by`, co-author trailers, or emoji unless explicitly requested.

Example:

```
feat(admin): add 14 interface locales and a language picker

Extend the console from en/zh to 14 locales and replace the single-button
toggle with a dropdown picker. Dictionaries stay typed as
Record<MessageKey, string>, so a missing key fails vue-tsc instead of falling
back at runtime.
```

## Generated text

- Code comments, log lines, error messages, and identifier names are English (AGENTS.md §4.11).
- Only user-visible strings inside `src/packages/admin/src/locales/**` (and the endonyms in
  `LOCALE_OPTIONS`) may contain Chinese; everything else stays English.
- Shell scripts under `bin/` must contain English text only (AGENTS.md §4.10).
