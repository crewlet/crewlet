package jetstreamtest

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

// firstPort is the lowest port [freePorts] hands out, above most of what a machine serves by
// itself. One that is in use all the same is passed over.
const firstPort = 10240

// portsFrom is where [freePorts] begins in this process, anywhere, since another suite may be at
// it too, and portsTried how many it tried since.
var (
	portsFrom  = rand.IntN(1 << 16)
	portsTried atomic.Int64
)

// kernelPorts is the lowest port the kernel gives away by itself, to a bind of port 0 and as an
// outgoing connection's own: what Linux says of itself, else IANA's, which darwin keeps to.
var kernelPorts = sync.OnceValue(func() int {
	var low int
	said, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err == nil {
		_, err = fmt.Sscan(string(said), &low)
	}
	if err != nil {
		return 49152
	}
	return low
})

// freePorts reserves n ports nobody uses, and that nobody is given by chance once they are let go.
//
// A MEMBER'S PORT IS BOUND AGAIN after a restart, and a relay's after a partition, on the number
// its peers dial. One the kernel gives away could be any socket's by then
// (crewlet/crewlet#666), so these lie below its range, and none comes twice in a process
// before every other did. Where that range leaves nothing below it, they are the kernel's
// after all, held open together so that none comes twice in one call.
//
// ctx bounds the reservation, so an attempt whose wall-clock ceiling has expired does not start
// by asking for ports it will not use.
func freePorts(ctx context.Context, t testing.TB, n int) []int {
	t.Helper()
	room := max(0, kernelPorts()-firstPort)
	ports := make([]int, 0, n)
	var lc net.ListenConfig
	for tried := 0; len(ports) < n; tried++ {
		port := 0
		if room > 0 {
			port = firstPort + (portsFrom+int(portsTried.Add(1)))%room
		}
		l, err := lc.Listen(ctx, "tcp", hostPort(port))
		if errors.Is(err, syscall.EADDRINUSE) && tried < room {
			continue
		}
		if err != nil {
			t.Fatalf("reserve a port: %v", err)
		}
		defer l.Close()
		//nolint:errcheck // Listen on a TCP address always yields *TCPAddr.
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	return ports
}
