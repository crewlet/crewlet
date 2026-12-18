//go:build !linux

package kubetest

import (
	"errors"
	"net"
	"os"
)

// errNoSubreaper is why a pod cannot run here: its reaper stands in for the
// pod's pause process as a child subreaper, which only Linux has, as only
// Linux runs a box pod.
var errNoSubreaper = errors.New("kubetest: a pod's processes need a child subreaper " +
	"(PR_SET_CHILD_SUBREAPER), which only Linux has")

func reap() error { return errNoSubreaper }

func serveExecs() error { return errNoSubreaper }

func askExec() error { return errNoSubreaper }

func socketPair() (ours, theirs *os.File, err error) { return nil, nil, errNoSubreaper }

func sendSpawn(*net.UnixConn, []byte, []int) error { return errNoSubreaper }
