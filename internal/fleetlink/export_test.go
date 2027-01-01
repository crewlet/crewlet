package fleetlink

import (
	"context"
	"net"
	"net/http"

	"github.com/coder/websocket"
)

// Open opens the connection that a link's TLS goes over, and proves nothing to anybody.
func (d Dialer) Open(ctx context.Context, address string) (net.Conn, error) {
	return d.open(ctx, address)
}

// Accepted is the other end of it, for whoever asks.
func Accepted(w http.ResponseWriter, r *http.Request) (net.Conn, error) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return nil, err
	}
	return newConn(ws, r.RemoteAddr), nil
}
