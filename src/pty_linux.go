//go:build linux

// Pseudo-terminals for terminal actions (terminal.go), with the standard library's syscalls.
package unidash

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

// ioctl runs an ioctl on f through its raw connection, which leaves f in the poller (f.Fd() wouldn't: a read blocked in
// a goroutine would then outlive f.Close).
func ioctl(f *os.File, req uint, arg unsafe.Pointer) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := rc.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(req), uintptr(arg))
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// openPTY opens a new pseudo-terminal: its master end, for the one who types, and its slave end, the process's terminal.
func openPTY() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var unlock int32
	var n uint32
	if err = ioctl(master, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err == nil {
		err = ioctl(master, syscall.TIOCGPTN, unsafe.Pointer(&n))
	}
	if err == nil {
		slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	}
	if err != nil {
		master.Close()
		return nil, nil, fmt.Errorf("opening a terminal: %w", err)
	}
	return master, slave, nil
}

// setTermSize sets a terminal's size, which sends its process SIGWINCH.
func setTermSize(f *os.File, cols, rows int) error {
	ws := [4]uint16{uint16(rows), uint16(cols)}
	return ioctl(f, syscall.TIOCSWINSZ, unsafe.Pointer(&ws))
}

// termSize reads a terminal's size.
func termSize(f *os.File) (cols, rows int, err error) {
	var ws [4]uint16
	err = ioctl(f, syscall.TIOCGWINSZ, unsafe.Pointer(&ws))
	return int(ws[1]), int(ws[0]), err
}

// makeRaw puts a terminal in raw mode, as ssh does on its side: every byte goes through as it is, for a terminal at
// the other end (a container's) to echo and edit. It returns how to put it back.
func makeRaw(f *os.File) (restore func(), err error) {
	var t syscall.Termios
	if err := ioctl(f, syscall.TCGETS, unsafe.Pointer(&t)); err != nil {
		return nil, err
	}
	old := t
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	t.Oflag &^= syscall.OPOST
	t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cflag &^= syscall.CSIZE | syscall.PARENB
	t.Cflag |= syscall.CS8
	t.Cc[syscall.VMIN], t.Cc[syscall.VTIME] = 1, 0
	if err := ioctl(f, syscall.TCSETS, unsafe.Pointer(&t)); err != nil {
		return nil, err
	}
	return func() { ioctl(f, syscall.TCSETS, unsafe.Pointer(&old)) }, nil
}

// ttyAttr makes the process the leader of a new session whose controlling terminal is its standard input.
func ttyAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
}
