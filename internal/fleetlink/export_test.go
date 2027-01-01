package fleetlink

import (
	"context"
	"net"
)

// Open opens the connection that a link's TLS goes over, and proves nothing to anybody.
func (d Dialer) Open(ctx context.Context, address string) (net.Conn, error) {
	return d.open(ctx, address)
}
