//go:build unix

package main

import "syscall"

// detached is a turn's beat's process attributes: a session of its own, so the
// harness ending its Stop hook's process group ends no beat.
func detached() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
