//go:build windows

package procman

import (
	"os/exec"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestHideWindowPreparePreservesSysProcAttr(t *testing.T) {
	t.Run("WithHideWindow preserves caller fields and sets CREATE_NO_WINDOW", func(t *testing.T) {
		pm := NewProcman()
		t.Cleanup(func() { _ = pm.Shutdown() })

		raw := exec.Command("cmd.exe", "/c", "echo", "hi")
		raw.SysProcAttr = &syscall.SysProcAttr{
			CmdLine:       `cmd.exe /c echo hi`,
			CreationFlags: windows.BELOW_NORMAL_PRIORITY_CLASS,
		}
		ecmd, err := pm.NewExecCmdFromCmd(raw, WithHideWindow())
		if err != nil {
			t.Fatalf("NewExecCmdFromCmd: %v", err)
		}
		if err := prepareExecCmd(ecmd); err != nil {
			t.Fatalf("prepareExecCmd: %v", err)
		}
		t.Cleanup(func() { cleanupExecCmd(ecmd) })

		attr := raw.SysProcAttr
		if !attr.HideWindow {
			t.Error("expected SysProcAttr.HideWindow to be true")
		}
		wantFlags := uint32(windows.BELOW_NORMAL_PRIORITY_CLASS | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW)
		if attr.CreationFlags != wantFlags {
			t.Errorf("CreationFlags = 0x%x, want 0x%x", attr.CreationFlags, wantFlags)
		}
		if attr.CmdLine != `cmd.exe /c echo hi` {
			t.Errorf("CmdLine = %q, want preserved caller CmdLine", attr.CmdLine)
		}
		if !ecmd.platform.noConsole {
			t.Error("expected platform.noConsole to be true")
		}
	})

	t.Run("without WithHideWindow console inheritance stays default", func(t *testing.T) {
		pm := NewProcman()
		t.Cleanup(func() { _ = pm.Shutdown() })

		raw := exec.Command("cmd.exe")
		ecmd, err := pm.NewExecCmdFromCmd(raw)
		if err != nil {
			t.Fatalf("NewExecCmdFromCmd: %v", err)
		}
		if err := prepareExecCmd(ecmd); err != nil {
			t.Fatalf("prepareExecCmd: %v", err)
		}
		t.Cleanup(func() { cleanupExecCmd(ecmd) })

		if raw.SysProcAttr.HideWindow {
			t.Error("expected HideWindow to remain false by default")
		}
		if raw.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW != 0 {
			t.Error("expected CREATE_NO_WINDOW to remain unset by default")
		}
		if ecmd.platform.noConsole {
			t.Error("expected platform.noConsole to be false by default")
		}
	})

	t.Run("caller-supplied no-console creation flags detected", func(t *testing.T) {
		for _, flag := range []uint32{
			windows.CREATE_NO_WINDOW,
			windows.DETACHED_PROCESS,
			windows.CREATE_NEW_CONSOLE,
		} {
			pm := NewProcman()
			t.Cleanup(func() { _ = pm.Shutdown() })

			raw := exec.Command("cmd.exe")
			raw.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flag}
			ecmd, err := pm.NewExecCmdFromCmd(raw)
			if err != nil {
				t.Fatalf("NewExecCmdFromCmd: %v", err)
			}
			if err := prepareExecCmd(ecmd); err != nil {
				t.Fatalf("prepareExecCmd: %v", err)
			}
			t.Cleanup(func() { cleanupExecCmd(ecmd) })

			if !ecmd.platform.noConsole {
				t.Errorf("expected platform.noConsole for flag 0x%x", flag)
			}
		}
	})
}

func TestIsNoConsoleError(t *testing.T) {
	for _, err := range []error{
		windows.ERROR_INVALID_HANDLE,
		windows.ERROR_INVALID_PARAMETER,
		windows.ERROR_GEN_FAILURE,
	} {
		if !isNoConsoleError(err) {
			t.Errorf("isNoConsoleError(%v) = false, want true", err)
		}
	}
	for _, err := range []error{
		nil,
		windows.ERROR_ACCESS_DENIED,
	} {
		if isNoConsoleError(err) {
			t.Errorf("isNoConsoleError(%v) = true, want false", err)
		}
	}
}
