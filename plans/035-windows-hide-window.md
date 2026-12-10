# #035: Opt-in hidden console window and no-console `Stop()` handling on Windows

**Type**: feature
**GitHub Issue**: [#35](https://github.com/mainvec/procman/issues/35)
**Branch**: feat/35-windows-hide-window

## Progress

- [x] T1: Export `WithHideWindow()` option and wire it through `ExecCmd` and defaults
- [x] T2: Configure `HideWindow` and `CREATE_NO_WINDOW` in Windows `prepareExecCmd` while preserving caller `SysProcAttr`
- [x] T3: Cleanly fall back to `forceKill` returning `nil` in `Stop()` when no shared console exists on Windows
- [x] T4: Add portable and Windows-specific tests (including detached console-less parent helper)
- [x] T5: Update `README.md` and `doc.go`

## Problem / Goal

When a Windows GUI host (`-ldflags="-H windowsgui"`) or Windows Service starts console-subsystem
child processes via `procman`, Windows opens a visible console window for every child even when
`Stdout` and `Stderr` are redirected to pipes.

Two related gaps make this difficult for consumers:

1. **No built-in option to suppress console windows.** `NewExecCmd` exposes no `*exec.Cmd` to
   configure `SysProcAttr`, and `NewExecCmdFromCmd` forces callers to maintain Windows-only
   build-tagged helpers that coordinate with `procman`'s own `CreationFlags`.
2. **`Stop()` returns an error when there is no shared console.** On Windows, `gracefulSignal`
   calls `GenerateConsoleCtrlEvent(CTRL_BREAK_EVENT, pid)`. When the parent has no console
   (GUI app or Windows Service) or the child was started with `CREATE_NO_WINDOW` /
   `DETACHED_PROCESS` / `CREATE_NEW_CONSOLE`, `GenerateConsoleCtrlEvent` fails (typically
   `ERROR_INVALID_HANDLE` or `ERROR_INVALID_PARAMETER`). `stopRunning` then falls back to
   `forceKill`, stops the process, and still returns `signalErr`.

Success looks like: callers can opt in to hidden console windows with `WithHideWindow()`
(including via `WithDefaultExecCmdOptions`), and `Stop()` / `StopAll()` / `Shutdown()` return
`nil` after cleanly terminating the process (or Job Object tree) whenever no shared console is
available.

## Goals

- Export an opt-in `WithHideWindow()` `ExecCmdOption` (no-op on non-Windows; works with
  `WithDefaultExecCmdOptions`).
- On Windows, set `SysProcAttr.HideWindow = true` and OR `windows.CREATE_NO_WINDOW` into
  `SysProcAttr.CreationFlags` while preserving caller-supplied `SysProcAttr` fields and
  `CREATE_NEW_PROCESS_GROUP` / `CREATE_SUSPENDED`.
- In `Stop()`, when no shared console exists (either known upfront via `WithHideWindow()` or
  caller-supplied `CREATE_NO_WINDOW` / `DETACHED_PROCESS` / `CREATE_NEW_CONSOLE`, or observed
  when `GenerateConsoleCtrlEvent` fails with a no-console error), fall back to `forceKill` and
  return `nil` if termination succeeds.
- Keep default behavior unchanged for console-hosted CLI callers that rely on inherited consoles
  and `CTRL_BREAK_EVENT` graceful shutdown.

## Non-goals

- **Using `AttachConsole`/`FreeConsole` to send `CTRL_BREAK_EVENT` across consoles.** Console
  attachment is process-global on Windows and unsafe under concurrent `Stop` / `StopAll` calls
  or in hosts that manage their own console.
- **Making hidden windows the default.** Console-hosted callers continue to inherit consoles and
  receive `CTRL_BREAK_EVENT` unless they opt in with `WithHideWindow()`.

## Proposed Design

### Option: `WithHideWindow()`

`WithHideWindow()` sets `o.hideWindow = true` on `execCmdOptions`, copied onto `ExecCmd`. It is
an enable-only option like `WithProcessTreeTermination()` and `WithAutoRemove()`, so it works
both per command and via `WithDefaultExecCmdOptions`. On Unix it has no effect.

### Windows `prepareExecCmd`

In `procman_windows.go`:
- Always preserve existing `child.cmd.SysProcAttr` fields and OR `windows.CREATE_NEW_PROCESS_GROUP`
  into `CreationFlags`.
- When `child.hideWindow` is true, set `child.cmd.SysProcAttr.HideWindow = true` and OR
  `windows.CREATE_NO_WINDOW` into `CreationFlags`.
- Record `child.platform.noConsole = true` when `child.hideWindow` is set or when the caller's
  `CreationFlags` already include `CREATE_NO_WINDOW`, `DETACHED_PROCESS`, or
  `CREATE_NEW_CONSOLE`.

### Clean no-console fallback in `Stop()`

Introduce an internal sentinel error `errGracefulSignalUnavailable` in `procman.go`:

- On Windows, `gracefulSignal` returns `errGracefulSignalUnavailable` immediately when
  `child.platform.noConsole` is true, or when `GenerateConsoleCtrlEvent` fails with a
  no-console error (`ERROR_INVALID_HANDLE`, `ERROR_INVALID_PARAMETER`, or `ERROR_GEN_FAILURE`).
  Other unexpected errors are still returned unchanged.
- In `ExecCmd.stopRunning`:
  - When `signalErr` is `errGracefulSignalUnavailable`:
    - Call `forceKill(c)`.
    - If `forceKill(c)` fails, return `killErr` directly (without exposing the internal sentinel).
    - Wait for `<-doneChan`, and if `gracePeriod > 0`, also wait for `<-c.treeDone` (matching
      the existing forced-escalation contract for `WithProcessTreeTermination`).
    - Return `nil`.
  - When `signalErr` is any other error, existing behavior is preserved (`errors.Join(signalErr,
    killErr)` or `signalErr`).
- On Unix, `gracefulSignal` never returns `errGracefulSignalUnavailable`, so Unix behavior is
  unchanged.

## Affected Modules

- `procman.go`: `WithHideWindow()`, `hideWindow` field on `execCmdOptions`/`ExecCmd`, internal
  `errGracefulSignalUnavailable`, and fallback handling in `stopRunning`.
- `procman_windows.go`: `noConsole` flag on `platformState`, `HideWindow` + `CREATE_NO_WINDOW`
  in `prepareExecCmd`, no-console detection and `isNoConsoleError` in `gracefulSignal`.
- `hide_window_test.go`: portable tests for `WithHideWindow()` and default inheritance.
- `hide_window_windows_test.go`: Windows tests for `SysProcAttr` preservation, `WithHideWindow()`
  stop (direct and process-tree), caller-supplied `CREATE_NO_WINDOW`, `isNoConsoleError`, and
  a detached (`DETACHED_PROCESS`) console-less parent helper stopping a normal child.
- `README.md`, `doc.go`: document `WithHideWindow()` and Windows no-console `Stop()` behavior.

## Tasks

### T1: Export `WithHideWindow()` option and wire it through `ExecCmd` and defaults

**Outcome**: `WithHideWindow()` exists, is a no-op on non-Windows, and inherits via
`WithDefaultExecCmdOptions`.

**Verification**: `hide_window_test.go` and `procman_options_test.go`.

### T2: Configure `HideWindow` and `CREATE_NO_WINDOW` in Windows `prepareExecCmd`

**Outcome**: `prepareExecCmd` sets `HideWindow = true` and `CREATE_NO_WINDOW` while preserving
pre-existing `SysProcAttr` fields and `CREATE_NEW_PROCESS_GROUP` / `CREATE_SUSPENDED`.

**Verification**: `hide_window_windows_test.go` (`TestHideWindowPreparePreservesSysProcAttr`).

### T3: Cleanly fall back to `forceKill` returning `nil` in `Stop()` when no shared console exists

**Outcome**: `Stop()`, `StopAll()`, and `Shutdown()` succeed with `nil` error when stopping
hidden-window children or when invoked from a console-less host (GUI / Service), terminating
the full Job Object tree when `WithProcessTreeTermination()` is enabled.

**Verification**: `hide_window_windows_test.go` (hidden child direct + tree, caller
`CREATE_NO_WINDOW`, detached console-less parent helper, and `isNoConsoleError` unit test).

### T4: Add portable and Windows-specific tests

**Outcome**: Comprehensive tests pass locally and on Windows CI.

**Verification**: `go test ./... -race -count=1` locally + Windows CI matrix.

### T5: Update `README.md` and `doc.go`

**Outcome**: Document `WithHideWindow()` and the Windows no-console `Stop()` fallback in
`README.md` and `doc.go`.

**Verification**: `go vet ./...` and documentation review.
