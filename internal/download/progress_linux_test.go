package download_test

import (
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestTheProgressLineFitsANarrowTerminal(t *testing.T) {
	const columns = 30
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals here: %v", err)
	}
	defer master.Close()
	var unlock, number int32
	size := [4]uint16{24, columns}
	for request, arg := range map[uintptr]unsafe.Pointer{
		syscall.TIOCSPTLCK: unsafe.Pointer(&unlock),
		syscall.TIOCGPTN:   unsafe.Pointer(&number),
		syscall.TIOCSWINSZ: unsafe.Pointer(&size),
	} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), request, uintptr(arg)); errno != 0 {
			t.Skipf("no pseudo-terminals here: %v", errno)
		}
	}
	terminal, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals here: %v", err)
	}
	received := make(chan string)
	go func() {
		// Reading the master fails once the terminal is closed, which is the end of the output.
		output, _ := io.ReadAll(master)
		received <- string(output)
	}()

	downloadSlowly(t, "Opening Track", terminal, true)
	terminal.Close()
	checkRedrawn(t, strings.ReplaceAll(<-received, "\r\n", "\n"), "Opening Track", columns)
}
