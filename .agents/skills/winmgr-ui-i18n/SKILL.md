---
name: winmgr-ui-i18n
description: >-
  Auto update English and Vietnamese UI translations for rclone-winmgr whenever any UI text,
  component, modal, status message, or error toast is added or modified. Use this skill on
  every change under cmd/winmgr/ui/ or user-facing strings in cmd/winmgr/.
---

# Cloud Drive (`rclone-winmgr`) Bilingual UI Rule (Vietnamese & English)

Every visible UI change in `cmd/winmgr/ui/` MUST update **both** Vietnamese (`vi`) and English (`en`) together in synchronization, keeping non-technical friendly phrasing and zero mixed-language strings.

## Required Steps on Any UI Change

1. **Never hardcode raw display strings** inside `cmd/winmgr/ui/index.html` or `cmd/winmgr/ui/app.js`:
   - Static HTML elements: add `data-i18n="key"`, `data-i18n-ph="key"`, or `data-i18n-title="key"` alongside Vietnamese default text.
   - Dynamic JS strings (buttons, badges, `toast(...)`, `confirm(...)`, tooltips, dynamic status labels): call `t("key", vars)` from `cmd/winmgr/ui/i18n.js` (never concatenate untranslated technical terms).
   - Well-known default OneDrive names (`OneDrive Cá nhân` / `OneDrive Doanh nghiệp`) must pass through `localizeDriveName(...)` when displayed.
2. **Update BOTH `TRANSLATIONS.vi` and `TRANSLATIONS.en`** in `cmd/winmgr/ui/i18n.js`:
   - Use natural, friendly non-technical Vietnamese in `vi` (avoid CLI flags, HTTP codes, raw stack traces, or mixed English like "Online" / "Cache" / "Refresh").
   - Use natural, concise English in `en` matching every `vi` key and placeholder `{var}`.
   - If a render key cache (`lastHomeKey`, `lastCloudKey`, `lastQueueKey`) guards DOM updates, include `lang: getLang()` in the key so language switches re-render immediately.
3. **Verify 100% key parity & DOM IDs before finishing** (run from repo root if `node` is installed):
   ```powershell
   @'
   import { TRANSLATIONS } from "./cmd/winmgr/ui/i18n.js";
   import fs from "node:fs";
   const html = fs.readFileSync("cmd/winmgr/ui/index.html", "utf8");
   const js = fs.readFileSync("cmd/winmgr/ui/app.js", "utf8");
   const keys = new Set();
   for (const m of html.matchAll(/data-i18n(?:|-ph|-title)="([^"]+)"/g)) keys.add(m[1]);
   for (const m of js.matchAll(/\bt\("([^"]+)"/g)) keys.add(m[1]);
   const missingVi = [...keys].filter((k) => !(k in TRANSLATIONS.vi));
   const missingEn = [...keys].filter((k) => !(k in TRANSLATIONS.en));
   const missingIds = [...js.matchAll(/\bel\("([^"]+)"\)/g)].map((m) => m[1]).filter((id, i, a) => a.indexOf(id) === i && !html.includes(`id="${id}"`));
   if (missingVi.length || missingEn.length || missingIds.length) {
     console.error({ missingVi, missingEn, missingIds });
     process.exit(1);
   }
   '@ | node --input-type=module
   ```
4. **Run tests and rebuild**: run `go test -v ./cmd/winmgr/...` and `go vet ./cmd/winmgr/...` before deploying `rclone-winmgr.exe`.
