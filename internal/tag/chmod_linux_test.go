package tag_test

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"unsafe"

	"github.com/davidetoniatti/qoget/internal/qobuz/qobuztest"
	"github.com/davidetoniatti/qoget/internal/tag"
)

// refuseChmod makes the kernel answer EPERM to chmod on the calling goroutine's thread, as
// it does on a vfat mount. A seccomp filter cannot be lifted, so the goroutine stays locked
// to its thread and takes it along when it ends.
func refuseChmod() syscall.Errno {
	const (
		setNoNewPrivs = 38
		returnErrno   = 0x00050000
		returnAllow   = 0x7fff0000
	)
	runtime.LockOSThread()
	filter := []syscall.SockFilter{
		{Code: syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS}, // the system call's number
		{Code: syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K, Jf: 1, K: syscall.SYS_FCHMODAT},
		{Code: syscall.BPF_RET | syscall.BPF_K, K: returnErrno | uint32(syscall.EPERM)},
		{Code: syscall.BPF_RET | syscall.BPF_K, K: returnAllow},
	}
	program := syscall.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, setNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return errno
	}
	const filterMode = 2
	_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_SECCOMP, filterMode, uintptr(unsafe.Pointer(&program)))
	return errno
}

// Some mounts (vfat, some network shares) refuse chmod; the tags are written all the same.
func TestWriteFLACWhereTheModeCannotBeSet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "01. Opening Track.flac")
	if err := os.WriteFile(path, qobuztest.FixtureBytes("blank.flac"), 0o644); err != nil {
		t.Fatal(err)
	}

	var filterErr syscall.Errno
	var chmodErr, writeErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		if filterErr = refuseChmod(); filterErr == 0 {
			chmodErr = os.Chmod(path, 0o644)
			writeErr = tag.Write(path, sample())
		}
	}()
	<-done
	if filterErr != 0 {
		t.Skipf("no seccomp filters here: %v", filterErr)
	}
	if chmodErr == nil {
		t.Fatal("chmod was not refused")
	}

	if writeErr != nil {
		t.Fatalf("Write: %v", writeErr)
	}
	if _, fields, _ := qobuztest.ReadFLAC(t, path); fields["TITLE"] != "Opening Track" {
		t.Errorf("TITLE = %q", fields["TITLE"])
	}
}
