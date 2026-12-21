//go:build !unix

package main

import "syscall"

// detached is nil where no session of its own can be had: the helper runs only
// in a Linux box, and is compiled elsewhere only for the tree's build.
func detached() *syscall.SysProcAttr { return nil }
