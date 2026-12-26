package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/term"
)

// openTerminal returns the user's side of a new pseudo-terminal.
func openTerminal(t *testing.T) *os.File {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals here: %v", err)
	}
	t.Cleanup(func() { master.Close() })
	var unlock, number int32
	for request, arg := range map[uintptr]*int32{syscall.TIOCSPTLCK: &unlock, syscall.TIOCGPTN: &number} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), request, uintptr(unsafe.Pointer(arg))); errno != 0 {
			t.Skipf("no pseudo-terminals here: %v", errno)
		}
	}
	terminal, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals here: %v", err)
	}
	t.Cleanup(func() { terminal.Close() })
	return terminal
}

func TestInterruptedLoginRestoresTheEcho(t *testing.T) {
	terminal := openTerminal(t)
	state := func() *term.State {
		s, err := term.GetState(int(terminal.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := state()
	env, _ := testEnvironment(t, terminal)
	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan error, 1)
	go func() { done <- env.login(ctx, nil) }()

	deadline := time.Now().Add(5 * time.Second)
	for reflect.DeepEqual(state(), before) {
		if time.Now().After(deadline) {
			t.Fatal("login never turned the echo off")
		}
		time.Sleep(time.Millisecond)
	}
	cancel(errInterrupted)
	select {
	case err := <-done:
		if !errors.Is(err, errInterrupted) {
			t.Errorf("err = %v, want the interruption", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for the token after the interrupt")
	}
	if !reflect.DeepEqual(state(), before) {
		t.Error("the terminal was left without echo")
	}
}

// lateInterrupt is a context interrupted at the moment a command starts to wait on it.
type lateInterrupt struct {
	context.Context
	interrupt context.CancelCauseFunc
}

func (c lateInterrupt) Done() <-chan struct{} {
	c.interrupt(errInterrupted)
	return c.Context.Done()
}

// The echo must survive an interrupt that comes before the read has turned it off, too.
func TestInterruptAtThePromptLeavesTheEcho(t *testing.T) {
	for name, late := range map[string]bool{"before the read": false, "as the read starts": true} {
		t.Run(name, func(t *testing.T) {
			for range 5 {
				terminal := openTerminal(t)
				before, err := term.GetState(int(terminal.Fd()))
				if err != nil {
					t.Fatal(err)
				}
				env, _ := testEnvironment(t, terminal)
				ctx, cancel := context.WithCancelCause(context.Background())
				if late {
					ctx = lateInterrupt{ctx, cancel}
				} else {
					cancel(errInterrupted)
				}
				if err := env.login(ctx, nil); !errors.Is(err, errInterrupted) {
					t.Fatalf("err = %v, want the interruption", err)
				}
				// A read left behind has this long to turn the echo off.
				time.Sleep(5 * time.Millisecond)
				after, err := term.GetState(int(terminal.Fd()))
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(after, before) {
					t.Fatal("the terminal was left without echo")
				}
			}
		})
	}
}
