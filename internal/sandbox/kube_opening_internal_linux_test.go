package sandbox

import (
	"errors"
	"net"
	"strconv"
	"syscall"
	"testing"
	"time"

	"k8s.io/client-go/rest"
)

// A NODE THAT IS GONE TAKES NO CONNECTION, and holds nobody past the opening's bound
// either: the dialer has no limit of its own on it, and Linux gives up after some two
// minutes.
//
// Mutation, red by that wait: leave the opening to its caller's context.
func TestAnExecWhoseConnectionIsNeverTakenEnds(t *testing.T) {
	t.Parallel()
	cfg := &rest.Config{Host: "https://" + untakenAddr(t), TLSClientConfig: rest.TLSClientConfig{Insecure: true}}
	if handed, err := execOn(t.Context(), t, cfg, 100*time.Millisecond); !errors.Is(err, errKubeUnopened) || handed != 0 {
		t.Errorf("the exec = %v with %d bytes of its command read, want %v and none", err, handed, errKubeUnopened)
	}
}

// untakenAddr is an address whose connections are never taken: a listener whose queue is
// full, which Linux answers no further SYN for.
func untakenAddr(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err = errors.Join(syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}), syscall.Listen(fd, 0)); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(name.(*syscall.SockaddrInet4).Port))
	for range 8 {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			return addr
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
	t.Fatal("the listener's queue never filled")
	return ""
}
