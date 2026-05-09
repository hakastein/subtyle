# Save Progress Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Show a per-file progress bar in the toolbar while `SaveAll` runs, mirroring the existing `progress:scan` pattern, so users see what's happening during slow embedded-track extracts.

**Architecture:** Backend emits `progress:save` events with `{stage, current, total, message}` from `App.SaveAll` (one per file plus a `done` via `defer`). Frontend gains a `progressStore.save` stream, a listener in `MainView.vue`, and a bar block in `Toolbar.vue` bound to it. The Save button is disabled while a save is active. The output filename used in the event payload comes from a shared helper extracted from `SaveFile`'s path-derivation logic so the name is known *before* the slow extract runs.

**Tech Stack:** Go 1.22, Wails v2 runtime events, Vue 3 + Pinia, naive-ui, vue-i18n.

**Reference spec:** `docs/superpowers/specs/2026-05-09-save-progress-design.md`

---

## File Structure

- Modify: `app.go` — extract `outPathFor`; emit `progress:save` from `SaveAll`.
- Modify: `frontend/src/stores/progress.ts` — add `save` stream and start/update/finish helpers.
- Modify: `frontend/src/views/MainView.vue` — register `progress:save` listener.
- Modify: `frontend/src/components/Toolbar.vue` — render save bar; disable Save button while active.
- Modify: `frontend/src/i18n/en.json` and `frontend/src/i18n/ru.json` — add `toolbar.savingFile`.

No new files. No test files (this is UI plumbing on existing event patterns; the codebase has no automated tests for the toolbar/progress streams — manual verification only).

---

### Task 1: Extract output-path helper from `SaveFile`

The `progress:save` event must carry the destination filename, and we want to show it *before* the slow `EnsureFullTrack` runs. So the path-derivation logic currently inside `SaveFile` (app.go:608-626) needs to move to a helper that both `SaveAll` and `SaveFile` can call.

**Files:**
- Modify: `app.go` (add helper, refactor `SaveFile` to use it)

- [ ] **Step 1: Add the helper above `SaveFile`**

Insert this function in `app.go` immediately before `SaveFile` (around line 587). The logic is exactly what `SaveFile` does today, just moved.

```go
// outPathFor computes the output path for a save request, using the same
// rules SaveFile applies: embedded files go next to the video as
// "<videobase>.<title>.ass" (or "<videobase>.track<N>.ass" if no title);
// external files overwrite their original sf.Path.
//
// Used by both SaveFile (to actually write) and SaveAll (to label the
// progress event before the slow extract runs).
func (a *App) outPathFor(sf *parser.SubtitleFile, req SaveRequest) (string, error) {
	if sf.Source == "embedded" {
		if req.VideoPath == "" {
			return "", fmt.Errorf("videoPath required for embedded file %q", req.FileID)
		}
		videoDir := filepath.Dir(req.VideoPath)
		videoBase := strings.TrimSuffix(filepath.Base(req.VideoPath), filepath.Ext(req.VideoPath))
		var suffix string
		if sf.TrackTitle != "" {
			suffix = sanitizeFilename(sf.TrackTitle)
		} else {
			suffix = fmt.Sprintf("track%d", sf.TrackID)
		}
		return filepath.Join(videoDir, fmt.Sprintf("%s.%s.ass", videoBase, suffix)), nil
	}
	return sf.Path, nil
}
```

- [ ] **Step 2: Refactor `SaveFile` to use the helper**

Replace the path-derivation block in `SaveFile` (the `if sf.Source == "embedded"` block at app.go:608-626) so it calls `outPathFor`. Keep everything else (lookup, EnsureFullTrack, debug log, `parser.WriteFile`) untouched.

Old block (delete):

```go
	if sf.Source == "embedded" {
		if req.VideoPath == "" {
			return "", fmt.Errorf("videoPath required for embedded file %q", req.FileID)
		}
		// Save next to the video file.
		// Use track title if available: <videobase>.<title>.ass
		// Fall back to track index if title is empty: <videobase>.track<N>.ass
		videoDir := filepath.Dir(req.VideoPath)
		videoBase := strings.TrimSuffix(filepath.Base(req.VideoPath), filepath.Ext(req.VideoPath))
		var suffix string
		if sf.TrackTitle != "" {
			suffix = sanitizeFilename(sf.TrackTitle)
		} else {
			suffix = fmt.Sprintf("track%d", sf.TrackID)
		}
		outPath = filepath.Join(videoDir, fmt.Sprintf("%s.%s.ass", videoBase, suffix))
	} else {
		outPath = sf.Path
	}
```

New block:

```go
	outPath, err = a.outPathFor(&sf, req)
	if err != nil {
		return "", err
	}
```

- [ ] **Step 3: Verify build**

Run: `go build ./...`
Expected: builds clean, no compile errors.

- [ ] **Step 4: Commit**

```bash
git add app.go
git commit -m "refactor: extract outPathFor helper from SaveFile

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>"
```

---

### Task 2: Emit `progress:save` events from `SaveAll`

Now wrap the `SaveAll` loop with progress events. One event per iteration (before the slow `SaveFile` call), and a `done` event via `defer` so it fires whether the loop completes or returns early on error.

**Files:**
- Modify: `app.go` (replace body of `SaveAll`, around lines 638-648)

- [ ] **Step 1: Replace `SaveAll`**

Replace the existing `SaveAll` (app.go:636-648) with this version. Note the order of `defer` calls: the `done` emit is registered *after* `a.guard`, which means it runs *before* the guard's recover in defer-LIFO order — that is what we want, because the guard owns the `app:error` event and we want the bar cleared first.

```go
// SaveAll iterates over the provided save requests and calls SaveFile for each.
// Returns a list of paths that were written, one per successful save.
// Emits progress:save events so the UI can show a per-file progress bar.
func (a *App) SaveAll(requests []SaveRequest) (paths []string, err error) {
	defer a.guard("SaveAll", &err)
	defer runtime.EventsEmit(a.ctx, "progress:save", map[string]interface{}{"stage": "done"})

	total := len(requests)
	for i, req := range requests {
		// Resolve the destination filename up front so the user sees it during
		// the slow extract phase (EnsureFullTrack inside SaveFile), not after.
		var label string
		if sf, ok := a.snapshotParsed(req.FileID); ok {
			if p, perr := a.outPathFor(&sf, req); perr == nil {
				label = filepath.Base(p)
			} else {
				label = req.FileID
			}
		} else {
			label = req.FileID
		}

		runtime.EventsEmit(a.ctx, "progress:save", map[string]interface{}{
			"stage":   "saving",
			"current": i + 1,
			"total":   total,
			"message": label,
		})

		out, e := a.SaveFile(req)
		if e != nil {
			return paths, fmt.Errorf("saving %q: %w", req.FileID, e)
		}
		paths = append(paths, out)
	}
	return paths, nil
}
```

- [ ] **Step 2: Verify build**

Run: `go build ./...`
Expected: builds clean.

- [ ] **Step 3: Commit**

```bash
git add app.go
git commit -m "feat: emit progress:save events from SaveAll

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>"
```

---

### Task 3: Add `save` stream to `progressStore`

Mirror the existing `scan` and `load` triplets so the rest of the app can use the same shape it already knows.

**Files:**
- Modify: `frontend/src/stores/progress.ts`

- [ ] **Step 1: Add the `save` ref and helpers**

Edit `frontend/src/stores/progress.ts`. Add `save` next to `scan` and `load`, with matching `startSave / updateSave / finishSave` helpers, and export them from the store.

Add this block right after `finishLoad` (line 42):

```ts
  const save = ref<ProgressStream>(emptyStream())

  function startSave(message: string, total: number = 0): void {
    save.value = { active: true, message, current: 0, total }
  }

  function updateSave(current: number, total: number, message: string): void {
    save.value = { active: true, message, current, total }
  }

  function finishSave(): void {
    save.value = emptyStream()
  }
```

Then in the `return` block (lines 52-64) add `save`, `startSave`, `updateSave`, `finishSave`. The final return becomes:

```ts
  return {
    scan,
    load,
    save,
    preview,
    startScan,
    updateScan,
    finishScan,
    startLoad,
    updateLoad,
    finishLoad,
    startSave,
    updateSave,
    finishSave,
    startPreview,
    finishPreview,
  }
```

- [ ] **Step 2: Verify TypeScript compiles**

Run: `cd frontend && npx vue-tsc --noEmit`
Expected: no errors. (If `vue-tsc` is not available locally, skip — the Vite build at task 6 will catch type errors.)

- [ ] **Step 3: Commit**

```bash
git add frontend/src/stores/progress.ts
git commit -m "feat(frontend): add save progress stream to progressStore

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>"
```

---

### Task 4: Listen for `progress:save` in `MainView.vue`

Mirror the existing `progress:scan` listener.

**Files:**
- Modify: `frontend/src/views/MainView.vue` (around line 150 where `progress:scan` is registered)

- [ ] **Step 1: Add the listener**

Insert this block immediately after the `progress:scan` listener (after the closing `})` of that listener, before the `// Embedded tracks discovered ...` comment around line 160):

```ts
  window.runtime.EventsOn('progress:save', (data: unknown) => {
    const d = data as { stage: string; current?: number; total?: number; message?: string }
    if (d.stage === 'done') {
      progressStore.finishSave()
    } else {
      progressStore.updateSave(d.current ?? 0, d.total ?? 0, d.message ?? '')
    }
  })
```

Note: `progressStore` is already imported and used for the scan listener — no new imports needed. Verify by checking the top of the script block.

- [ ] **Step 2: Verify imports**

Run: `grep -n "useProgressStore\|progressStore" /home/hakastein/work/subtitles/frontend/src/views/MainView.vue | head`
Expected: `progressStore` already exists. If not, add `const progressStore = useProgressStore()` and the corresponding import — but it should already be there because the scan listener uses it.

- [ ] **Step 3: Commit**

```bash
git add frontend/src/views/MainView.vue
git commit -m "feat(frontend): subscribe to progress:save events

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>"
```

---

### Task 5: Render save progress in `Toolbar.vue` and disable Save button

**Files:**
- Modify: `frontend/src/components/Toolbar.vue`

- [ ] **Step 1: Update `canSave` computed**

Change `canSave` (Toolbar.vue:25) so the button is disabled while a save is in flight:

Old:

```ts
const canSave = computed(() => projectStore.dirty)
```

New:

```ts
const canSave = computed(() => projectStore.dirty && !progressStore.save.active)
```

- [ ] **Step 2: Add the save bar block to the template**

Insert this block in the template directly after the `scan-progress` div (Toolbar.vue:62-73), before `<NSelect>`:

```vue
    <div v-if="progressStore.save.active" class="scan-progress">
      <NProgress
        type="line"
        :percentage="progressStore.save.total > 0
          ? Math.round((progressStore.save.current / progressStore.save.total) * 100)
          : 0"
        :indicator-placement="'inside'"
        :height="14"
        style="width: 200px"
      />
      <span class="scan-message">{{ t('toolbar.savingFile') }}: {{ progressStore.save.message }}</span>
    </div>
```

We deliberately reuse the `scan-progress` and `scan-message` CSS classes — same visual treatment, no need to duplicate styles. The `v-if` mutual exclusion is fine because save and scan never overlap in practice (scan happens at folder open, save requires `dirty`).

- [ ] **Step 3: Verify**

Run: `grep -n "savingFile\|progressStore.save" /home/hakastein/work/subtitles/frontend/src/components/Toolbar.vue`
Expected: shows the new `canSave` line and the new template block.

- [ ] **Step 4: Commit**

```bash
git add frontend/src/components/Toolbar.vue
git commit -m "feat(frontend): render save progress bar in toolbar

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>"
```

---

### Task 6: Add i18n key `toolbar.savingFile`

**Files:**
- Modify: `frontend/src/i18n/en.json`
- Modify: `frontend/src/i18n/ru.json`

- [ ] **Step 1: Update en.json**

Old:

```json
  "toolbar": { "open": "Open Folder", "save": "Save", "undo": "Undo", "redo": "Redo" },
```

New:

```json
  "toolbar": { "open": "Open Folder", "save": "Save", "undo": "Undo", "redo": "Redo", "savingFile": "Saving" },
```

- [ ] **Step 2: Update ru.json**

Old:

```json
  "toolbar": { "open": "Открыть папку", "save": "Сохранить", "undo": "Отменить", "redo": "Повторить" },
```

New:

```json
  "toolbar": { "open": "Открыть папку", "save": "Сохранить", "undo": "Отменить", "redo": "Повторить", "savingFile": "Сохраняю" },
```

- [ ] **Step 3: Commit**

```bash
git add frontend/src/i18n/en.json frontend/src/i18n/ru.json
git commit -m "i18n: add toolbar.savingFile key

Co-Authored-By: Claude Opus 4.7 (1M context) <noreply@anthropic.com>"
```

---

### Task 7: Build and manual verification

This codebase ships a Wails app — there are no JS unit tests for UI plumbing. The user instruction is `wails build -platform windows/amd64` after every code change.

**Files:** none (build only)

- [ ] **Step 1: Build**

Run: `cd /home/hakastein/work/subtitles && wails build -platform windows/amd64`
Expected: build succeeds; binary updated under `build/bin/`.

- [ ] **Step 2: Hand off to user for manual verification**

Tell the user the build is ready and what to test:

1. Open a folder with **3+ embedded ASS tracks** (where extraction will be slow).
2. Modify a style across all of them so all are dirty.
3. Click Save.
4. Verify:
   - The progress bar appears in the toolbar next to where scan-progress would.
   - Counter advances `1 / N → N / N`.
   - Filename in the message changes per file.
   - Save button is disabled (greyed out) the whole time.
   - Bar disappears when finished.
5. Optional: trigger an error (e.g. point output at a read-only path) and verify the bar still disappears and the existing error toast still fires.

If anything looks wrong, report back. Otherwise the feature is done.

---

## Self-Review Notes

Spec coverage check:
- "Show progress bar in toolbar while SaveAll runs" → Tasks 2, 5.
- "current / total + filename being saved" → Tasks 2 (event payload), 3 (store), 5 (template).
- "Disable Save button while saving" → Task 5 step 1.
- "Reuse progress:scan / progressStore.scan pattern" → Tasks 3, 4, 5 all mirror the existing pattern; reuses CSS classes.
- "outPathFor helper extracted from SaveFile" → Task 1.
- "deferred done event" → Task 2 explicitly registers `defer runtime.EventsEmit(... "done" ...)` after `defer a.guard` so LIFO order clears the bar before the guard surfaces the error.
- "i18n key savingFile" → Task 6.
- "No cancellation, no sub-stages, no modal" → not in plan — correct, those are non-goals.

All steps contain concrete code or commands. No "TBD"/"similar to". File paths are absolute or repo-relative. Type/property names are consistent across tasks (`progressStore.save.active`, `startSave/updateSave/finishSave`, `progress:save`, `outPathFor`).
