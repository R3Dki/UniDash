//go:build !linux

package unidash

import (
	"errors"
	"os"
	"syscall"
)

var errNoPTY = errors.New("terminals work on Linux only for now")

func openPTY() (master, slave *os.File, err error)    { return nil, nil, errNoPTY }
func setTermSize(f *os.File, cols, rows int) error    { return errNoPTY }
func termSize(f *os.File) (cols, rows int, err error) { return 0, 0, errNoPTY }
func makeRaw(f *os.File) (restore func(), err error)  { return nil, errNoPTY }
func ttyAttr() *syscall.SysProcAttr                   { return nil }
