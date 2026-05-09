# Save Progress — Design

**Date:** 2026-05-09
**Branch:** feature/subtitle-editor
**Trigger:** Saving subtitle files can take seconds (per file) when an embedded track has not yet been fully extracted — `SaveFile` calls `EnsureFullTrack`, which runs `mkv.ExtractASSTrack` or falls back to ffmpeg. While this is happening the UI shows nothing, so the user thinks the app froze.

## Problem

`App.SaveAll` (app.go:638) iterates the requests synchronously. For each embedded file with no events loaded, `SaveFile` triggers a slow extract before writing. The frontend `projectStore.save()` (project.ts:540) just awaits `parserService.saveAll(requests)` — there is no progress feedback at all. Users with multiple embedded tracks see a dead UI for the whole duration.

## Goals

- Show a progress bar in the toolbar while `SaveAll` runs, with `current / total` and the name of the file being saved.
- Disable the Save button while a save is in progress.
- Reuse the existing `progress:scan` / `progressStore.scan` pattern — no new infrastructure.

## Non-goals

- No cancellation. Save remains a blocking await.
- No sub-stage breakdown (extract vs write). The bar advances per file, not per phase.
- No modal, no per-file toasts. One narrow toolbar bar, mirror of scan.
- No background queue. Save is still serial.

## Architecture

### Backend

- New event: `progress:save` with payload `{stage: "saving"|"done", current: int, total: int, message: string}`.
- `App.SaveAll` emits one `progress:save` event before each `SaveFile` call (current = i+1, total = len(requests), message = output filename), and a final `{stage:"done"}` via `defer`. The `defer` guarantees the bar disappears on error too.
- `message` is the basename of the eventual output path. To know the name *before* the slow extract runs, the path-derivation logic in `SaveFile` (the embedded `<videobase>.<title>.ass` / external `sf.Path` rules) is extracted into a small helper `outPathFor(sf, req) (string, error)` and called in both `SaveAll` (for the event message) and `SaveFile` (for the actual write). Same logic, one source.

### Frontend

- `progressStore` gains a third stream `save: ProgressStream`, with `startSave / updateSave / finishSave` matching the existing `scan` and `load` triplets.
- `MainView.vue` adds a `progress:save` listener mirroring the existing `progress:scan` listener.
- `Toolbar.vue` renders the same `<NProgress>` block used for scan, bound to `progressStore.save`. The two are mutually exclusive in practice (save requires `dirty`, scan happens at folder open) so they can share the same slot.
- The Save button gets `:disabled="!canSave || progressStore.save.active"` so it cannot be re-clicked mid-save.

### i18n

One key added: `toolbar.savingFile` — short label rendered before the filename (en: "Saving", ru: "Сохраняю"). Final visible text is `Saving: movie.title.ass`.

The filename itself comes from the backend event payload and is not localized.

## Failure modes

- `SaveFile` returns an error mid-loop: `SaveAll` already returns early with `paths`. The `defer` on the `progress:save` "done" event ensures the bar is cleared. The existing `app:error` toast handles surfacing the error to the user.
- Panic inside `SaveAll`: caught by the existing `defer a.guard("SaveAll", &err)`. The `defer` for the "done" event must run *after* the guard's recover (i.e. be the first defer registered or be inside a nested function), otherwise the bar can be left stuck.

## Testing

- Manual: open a folder with 3+ embedded ASS tracks, modify a style across all of them, click Save. Verify bar appears, advances 1→3, message changes per file, bar disappears, button stays disabled during.
- Manual: trigger a save error (e.g. read-only output dir). Verify bar disappears and `app:error` toast still fires.
- No automated tests — this is pure UI plumbing on top of an existing pattern that already has manual coverage.
