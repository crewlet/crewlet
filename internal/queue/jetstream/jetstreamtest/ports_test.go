package jetstreamtest

import (
	"net"
	"testing"
)

// A MEMBER'S PORT IS STILL FREE WHEN IT COMES BACK. It is let go while the member is down, so one
// the kernel gives away by itself could be any socket's by then, and one handed out again
// another cluster's.
//
// Mutation: ask the kernel for the port, or go on from the first one at every call.
func TestAPortHandedOutIsNobodyElsesByChance(t *testing.T) {
	t.Parallel()
	low := kernelPorts()
	if low <= firstPort {
		t.Logf("this machine gives away every port from %d on, so none below them is left to hand out", low)
		return
	}
	seen := map[int]bool{}
	for range 40 {
		for _, port := range freePorts(t.Context(), t, 10) {
			if port >= low {
				t.Errorf("port %d was handed out, and the kernel gives away all from %d on", port, low)
			}
			if seen[port] {
				t.Errorf("port %d was handed out twice", port)
			}
			seen[port] = true
		}
	}
}

// THE KERNEL'S OWN PORTS ARE KNOWN FOR WHAT THEY ARE, or the test above proves nothing: neither a
// listener that asks for any port nor a connection's own end is given one below them.
//
// Mutation: say that they begin at 65000.
func TestTheKernelGivesAwayNoPortBelowItsRange(t *testing.T) {
	t.Parallel()
	low := kernelPorts()
	for range 100 {
		var lc net.ListenConfig
		l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		var d net.Dialer
		conn, err := d.DialContext(t.Context(), "tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		for what, addr := range map[string]net.Addr{"a listener": l.Addr(), "a connection": conn.LocalAddr()} {
			//nolint:errcheck // Both ends of a TCP connection are *TCPAddr.
			if port := addr.(*net.TCPAddr).Port; port < low {
				t.Errorf("the kernel gave %s port %d, below the %d its range is said to begin at", what, port, low)
			}
		}
		_ = conn.Close()
		_ = l.Close()
	}
}
