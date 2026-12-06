package utils

import (
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestApplyTHPDisable(t *testing.T) {
	old := prctl
	t.Cleanup(func() { prctl = old })

	calls := 0
	var gotOption int
	var gotArg2 uintptr
	prctl = func(option int, arg2, arg3, arg4, arg5 uintptr) error {
		calls++
		gotOption = option
		gotArg2 = arg2
		return nil
	}

	if err := ApplyTHPDisable(false); err != nil {
		t.Fatalf("false returned %v", err)
	}
	if calls != 0 {
		t.Fatalf("false called prctl %d times", calls)
	}

	if err := ApplyTHPDisable(true); err != nil {
		t.Fatalf("true returned %v", err)
	}
	if calls != 1 || gotOption != unix.PR_SET_THP_DISABLE || gotArg2 != 1 {
		t.Fatalf("prctl call = %d, option %d, arg2 %d", calls, gotOption, gotArg2)
	}
}

func TestApplyTHPDisablePropagatesError(t *testing.T) {
	old := prctl
	t.Cleanup(func() { prctl = old })

	want := errors.New("no prctl")
	prctl = func(int, uintptr, uintptr, uintptr, uintptr) error { return want }
	if err := ApplyTHPDisable(true); !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
}

func TestApplyTHPDisableInheritedByChild(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("prctl is Linux-only")
	}
	if err := unix.Prctl(unix.PR_SET_THP_DISABLE, 1, 0, 0, 0); err != nil {
		t.Skipf("PR_SET_THP_DISABLE unsupported: %v", err)
	}
	t.Cleanup(func() {
		_ = unix.Prctl(unix.PR_SET_THP_DISABLE, 0, 0, 0, 0)
	})

	out, err := exec.Command("sh", "-c", "grep THP_enabled /proc/self/status").CombinedOutput()
	if err != nil {
		t.Skipf("cannot inspect child status: %v: %s", err, out)
	}
	if !strings.Contains(string(out), "THP_enabled:\t0") {
		t.Fatalf("child did not inherit THP disable: %s", out)
	}
}
