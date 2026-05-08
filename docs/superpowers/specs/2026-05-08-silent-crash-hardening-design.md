# Silent Crash Hardening — Design

**Date:** 2026-05-08
**Branch:** feature/subtitle-editor
**Trigger:** A user reported the app died silently while extracting embedded subtitles — window vanished, no error, no log shown.

## Problem

The app can die without leaving any user-visible trace. Specifically:

1. **Concurrent map access on `App.parsedFiles`.** The map is read/written from multiple Wails-bound methods (`ExtractTrack`, `EnsureFullTrack`, `GeneratePreviewFrame`, `SaveFile`, `ParseFile`) which Wails dispatches on independent goroutines. There is no mutex. Concurrent map access in Go is a **fatal runtime error that `recover()` does not catch** — the runtime kills the process. This is the most plausible cause of "window just disappeared during extract."
2. **`main()` has no top-level recover and `log.Fatal` writes only to stderr.** On a GUI build (Windows), `os.Stderr` is not connected to anything visible, so any panic in init/shutdown or any `wails.Run` error vanishes.
3. **Nine Wails-bound methods lack panic recovery** (the `defer a.guard(...)` pattern is only applied to 5 of 14). A panic in any unguarded method (e.g. `SaveFile`, `Autosave`, `GetVideoDuration`) crashes the entire process.
4. **Errors are silently swallowed in scan paths.** `ScanFolder` discards `scanEmbeddedTracks` errors (`return result, nil`); the per-file `ListTracks` failure inside `scanEmbeddedTracks` is `continue`'d without logging. A malformed video can also hang the scan because `context.Background()` never times out.
5. **The `app:error` event is dropped into a hidden debug store.** Users have no way to know the backend reported an error unless they happen to open the debug panel.
6. **Go runtime fatals (concurrent map, stack overflow) write to `os.Stderr`** which is /dev/null on a Windows GUI build. The dump is lost.

## Goals

- Eliminate the concurrent-map root cause.
- Catch panics in every Wails-bound method.
- Catch panics that bypass per-method guards in `main()`.
- Capture Go runtime fatals (which `recover()` cannot catch) by redirecting stderr to a file.
- Make every backend error visible to the user without requiring the debug panel.
- On the next launch after a crash, surface a dialog pointing at the dump.

## Non-goals

- No changes to `internal/parser`, `internal/preview`, `internal/project`, or `internal/scan` internals beyond what's needed to plumb crash context.
- No structured-JSON logging. Plain-text dump is sufficient.
- No centralized logger refactor. The existing debug store stays as-is.
- No attempt to recover from CGO/webview-level segfaults. Out of scope; not recoverable from Go.

## Architecture

Three layers of defense, each catches a different failure class:

```
[Process layer]   main() → defer recover → crashlog.WriteFatal → ShowFatalMessage → os.Exit
                  Wails-Run-returned-error → same path
                  os.Stderr redirected to <dataDir>/stderr.log
                                ↑ catches panics that bypass guard, plus Go runtime fatals via stderr capture

[Method layer]    each Wails-bound method → defer a.guard(name, &err)
                                ↑ catches panic during one RPC call; process keeps running

[State layer]     parsedFiles guarded by sync.RWMutex
                  crashlog.SetContext("ExtractTrack <file> track=<n>") around risky operations
                                ↑ removes the concurrent-map fatal source; enriches dumps
```

On the next launch, the frontend asks the backend whether the previous run produced an unacknowledged crash dump (or stderr-fatal text); if yes, a blocking `n-dialog` appears with the dump path and an "Open log" action.

## Components

### crashlog package extensions

`internal/crashlog/crashlog.go` — additions, no breaking changes:

- `WriteFatal(label string, r interface{}, stack []byte)` — public; called from `main()`'s deferred recover and from the post-`wails.Run` error branch. Does not require having recovered: caller passes the value (and an optional stack from `debug.Stack()`).
- `SetContext(s string)` / `ClearContext()` — protected by an internal `sync.RWMutex`. The current context string is included in any dump produced while it is set ("Operation: ExtractTrack <file.mkv> track=2"). Threadsafe so concurrent extracts don't clobber each other; on conflict the latest set wins, which is acceptable since dumps are advisory.
- `LastUnacknowledged() *CrashInfo` — reports a crash from the **previous** run. Returns `*CrashInfo{Time, Label, Path, StderrTail}` if EITHER:
  - `crash.log` exists and is non-empty (a guarded panic was recovered last run), OR
  - `stderr.prev.log` contains a line matching `panic:`, `fatal error:`, `runtime:`, or `goroutine ` (an unrecoverable Go runtime fatal happened last run).
  Returns `nil` if neither file shows trouble. `Path` points at whichever file the user should open (prefer `crash.log` if both exist). `StderrTail` is the last ~4KB of `stderr.prev.log` filtered to those keywords; empty if no stderr fatal.
- `Acknowledge() error` — renames `crash.log` → `crash.<RFC3339>.log` and deletes `stderr.prev.log`. Idempotent (no-op if files don't exist). Prevents the modal from showing repeatedly.
- `ShowFatalMessage(title, body string)` — cross-platform popup. Implemented via build-tags:
  - `crashlog_windows.go`: `golang.org/x/sys/windows` `MessageBoxW(0, body, title, MB_OK|MB_ICONERROR|MB_SYSTEMMODAL)`. Already a transitive dep via Wails — verify before assuming.
  - `crashlog_other.go`: writes to stderr only (Linux dev environments will see it; we are not building Linux GUI for end users).

### main.go rewrite

```go
func main() {
    dataDir := resolveDataDir()  // factored out of newApp's body
    crashlog.Init(dataDir)
    crashlog.RedirectStderr()    // opens <dataDir>/stderr.log, replaces os.Stderr

    defer func() {
        if r := recover(); r != nil {
            crashlog.WriteFatal("main", r, debug.Stack())
            crashlog.ShowFatalMessage("Subtitle Editor crashed",
                "The application crashed.\nDetails: "+crashlog.Path())
            os.Exit(2)
        }
    }()

    app := newAppWithDataDir(dataDir)
    err := wails.Run(&options.App{...})
    if err != nil {
        crashlog.WriteFatal("wails.Run", err, nil)
        crashlog.ShowFatalMessage("Subtitle Editor failed to start",
            "Could not start the UI.\nDetails: "+crashlog.Path())
        os.Exit(1)
    }
}
```

`crashlog.Init` is moved out of `app.startup` so it runs before any wails machinery. `newApp` is split into `resolveDataDir()` + `newAppWithDataDir(dataDir)` so both `main` and the constructor share the same path.

### crashlog.RedirectStderr

Order on each startup:

1. If `<dataDir>/stderr.log` exists from the previous run, rename it to `stderr.prev.log` (overwriting any older `stderr.prev.log`).
2. Open a fresh `<dataDir>/stderr.log` for writing.
3. Assign `os.Stderr = f`. This is sufficient for Go runtime fatals (`panic`, `fatal error: concurrent map writes`, etc.) — the runtime writes via the `os.Stderr` variable.
4. On Windows additionally call `windows.SetStdHandle(STD_ERROR_HANDLE, f.Fd())` so child processes (ffmpeg) inherit the same target. On other OSes that step is a no-op.

`LastUnacknowledged` reads from `stderr.prev.log` (the previous run's stderr). `Acknowledge` deletes `stderr.prev.log`. The current run's `stderr.log` is left alone and only becomes `stderr.prev.log` on the next startup.

### app.go: parsedFiles synchronization

Add:

```go
parsedFilesMu sync.RWMutex
```

Helpers (private):

```go
func (a *App) getParsed(id string) (*parser.SubtitleFile, bool)
func (a *App) setParsed(sf *parser.SubtitleFile)
func (a *App) mutateParsed(id string, fn func(*parser.SubtitleFile)) bool  // returns false if not found
```

Every `a.parsedFiles[...]` access in `app.go` is replaced with one of these. Because some callers do "look up, mutate fields, store back," `mutateParsed` runs `fn` under the write lock to avoid a TOCTOU window.

### app.go: guard coverage

Add `defer a.guard(name, &err)` to:

- `SaveFile`, `SaveAll`
- `CheckAutosave`, `RestoreProject`, `Autosave`, `DeleteAutosave`
- `GetVideoDuration`
- `OpenFolder`
- `GetFfmpegDiag`

For methods without `error` returns, add a sibling helper:

```go
func (a *App) guardLog(name string) {
    if r := recover(); r != nil {
        _ = crashlog.RecoverFrom(name, r)
        if a.ctx != nil {
            runtime.EventsEmit(a.ctx, "app:error", fmt.Sprintf("panic in %s: %v", name, r))
        }
    }
}
```

Apply to: `IsFfmpegReady`, `GetFfmpegState`, `GetLocale`, `GetCrashLogPath`.

### app.go: stop swallowing scan errors

`ScanFolder`:

```go
if a.extractor != nil {
    if embedErr := a.scanEmbeddedTracks(dir, result); embedErr != nil {
        runtime.EventsEmit(a.ctx, "debug:log",
            fmt.Sprintf("scanEmbeddedTracks failed: %v", embedErr))
        runtime.EventsEmit(a.ctx, "app:error",
            fmt.Sprintf("Embedded subtitle scan failed: %v", embedErr))
        // continue — partial result is still useful
    }
}
```

`scanEmbeddedTracks` per-file:

```go
ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
tracks, err := a.extractor.ListTracks(ctx, videoPath)
cancel()
if err != nil {
    runtime.EventsEmit(a.ctx, "debug:log",
        fmt.Sprintf("ListTracks failed for %s: %v", name, err))
    continue
}
if len(tracks) == 0 {
    continue
}
```

### app.go: crash-context plumbing in extract paths

In `ExtractTrack`:

```go
crashlog.SetContext(fmt.Sprintf("ExtractTrack %s track=%d",
    filepath.Base(videoPath), trackIndex))
defer crashlog.ClearContext()
```

Same in `EnsureFullTrack`, `ParseFile`, `GeneratePreviewFrame`, `SaveFile`. Set early, clear via defer. The dump now identifies which file/track was being processed.

### app.go: crash-info API for the frontend

```go
func (a *App) GetLastCrash() *crashlog.CrashInfo {
    return crashlog.LastUnacknowledged()
}

func (a *App) AckCrash() error {
    return crashlog.Acknowledge()
}
```

Both bind via the existing `app` registration in `main.go`.

### Frontend: visible error toast

`frontend/src/main.ts`: remove the existing `app:error` listener (it only fed the debug store). The replacement lives in MainView so it can use `useMessage`.

`frontend/src/views/MainView.vue` mount block:

```ts
window.runtime.EventsOn('app:error', (msg: unknown) => {
  message.error(`Ошибка: ${msg}`, { duration: 0, closable: true })
  debug.error(`[backend] ${msg}`)
})
```

`duration: 0` means it stays until the user dismisses it.

### Frontend: previous-run-crashed dialog

Also in MainView mount, after debug listeners are registered:

```ts
const lastCrash = await projectService.getLastCrash()
if (lastCrash) {
  dialog.error({
    title: t('crash.previousRun.title'),  // "Приложение упало в прошлом запуске"
    content: t('crash.previousRun.content', { time: lastCrash.time, label: lastCrash.label }),
    positiveText: t('crash.previousRun.openLog'),
    negativeText: t('crash.previousRun.dismiss'),
    onPositiveClick: () => {
      window.runtime.BrowserOpenURL('file://' + lastCrash.path)
      void projectService.ackCrash()
    },
    onNegativeClick: () => { void projectService.ackCrash() },
    onClose: () => { void projectService.ackCrash() },
  })
}
```

Strings added to `frontend/src/i18n` (en + ru).

### Frontend: Wails type bindings

`frontend/src/wails.d.ts`: add `GetLastCrash(): Promise<CrashInfo|null>` and `AckCrash(): Promise<void>` to the `App` declaration. New `CrashInfo` type.

`frontend/src/services/project.ts`: thin wrappers `getLastCrash()` and `ackCrash()`.

## Error flow examples

**Panic during MKV extract (recoverable):**

```
mkvparse.ParsePath panics
→ defer crashlog.ClearContext (still runs)
→ defer a.guard("ExtractTrack", &err) recovers
→ crashlog.RecoverFrom writes dump including "Operation: ExtractTrack foo.mkv track=2"
→ runtime.EventsEmit("app:error", "panic in ExtractTrack: ...")
→ MainView shows red toast (duration: 0, closable)
→ frontend's extractTrack promise rejects; progress bar closes
→ process keeps running, user can try another file
```

**Concurrent map fatal (was: window vanishes silently):**

```
After fix: parsedFilesMu eliminates the source. The fatal cannot fire from this map.
If a different runtime fatal occurs (stack overflow, other map):
→ Go runtime writes "fatal error: ..." to os.Stderr (now redirected to stderr.log)
→ process exits
→ on next launch, RedirectStderr renames stderr.log → stderr.prev.log, opens fresh stderr.log
→ frontend calls GetLastCrash → LastUnacknowledged sees stderr.prev.log contains "fatal error:" → returns CrashInfo
→ frontend shows blocking dialog with "Open log" pointing at stderr.prev.log
→ user clicks Open Log, sees the runtime panic text and stack trace
```

**wails.Run returns an error:**

```
err := wails.Run(...) returns non-nil
→ crashlog.WriteFatal("wails.Run", err, nil) writes dump
→ ShowFatalMessage opens MessageBox "Subtitle Editor failed to start" + path to crash.log
→ os.Exit(1)
```

## Testing

**Unit tests:**

- `internal/crashlog/crashlog_test.go`:
  - `WriteFatal` creates the file with expected content (label, value, stack present).
  - `LastUnacknowledged` returns nil for empty dir, returns populated info when a dump exists, includes filtered stderr tail.
  - `Acknowledge` rotates files; second call is a no-op.
  - `SetContext`/`ClearContext` are race-clean under `-race`.

- `app_test.go` (new or extend existing):
  - `getParsed`/`setParsed`/`mutateParsed` are race-clean under `-race` with parallel goroutines.

**Manual triggers (debug menu in dev build only):**

- `Trigger panic` button → calls a method that panics. Expected: window stays, red toast, dump written with operation context.
- `Trigger fatal` button → induces concurrent map access on a separate `map[string]int` (so it actually fires). Expected: window dies. On relaunch: blocking dialog with "Open log" → stderr.prev.log shows the runtime fatal text.
- Open malformed `.mkv` → ListTracks times out at 30s; embedded scan continues; toast shows "Embedded subtitle scan failed: …" only if the higher-level call returned error; per-file failure logs to debug.

The "trigger" buttons live behind a build tag (`//go:build dev`) or behind a hidden hotkey in the debug overlay so they don't ship in release builds.

## Migration & risk

- **Breaking risk: `parsedFiles` lock contention.** RWMutex with reads predominating; preview/save take the write path only when actually mutating. Should be invisible at the user level.
- **`os.Stderr` redirection on Windows:** Go runtime fatals use the `os.Stderr` variable, so `os.Stderr = f` is what catches them. `windows.SetStdHandle` is only needed so ffmpeg child processes inherit the same target. Verify on a real Windows build before merging — this is the only fix that depends on platform behavior we cannot exercise from WSL.
- **MessageBoxW dependency:** if `golang.org/x/sys/windows` is not already a transitive dep, add it (sole new dep). Verify before merge.
- **Existing crash.log on disk:** may exist from prior runs without the new schema. `LastUnacknowledged` must tolerate any text and not crash on it. Ack rotates whatever is there.

## Out of scope (explicitly)

- Refactoring `parser`, `preview`, `project`, `scan` packages.
- Changing the debug store API.
- Linux/macOS native MessageBox (project targets Windows; Linux is dev-only per user profile).
- Tracking how often each crash type occurs (no telemetry).
