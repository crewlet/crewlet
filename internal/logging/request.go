package logging

import (
	"context"
	"errors"
	"log/slog"
	"strings"
)

// THE TWO ATTRIBUTES A REQUEST'S LINES ARE FOUND BY, each under one fixed name
// on every listener, so a collector can join a request's lines and mask the
// client's address without knowing which surface wrote them. internal/loggate
// refuses either name spelled anywhere else.
const (
	// RemoteKey names the client's address, resolved through the trusted
	// proxies (internal/api/auth's Guard.Client); written through [Remote].
	RemoteKey = "remote"

	// RequestIDKey names the request's id, which every line logged through a
	// *Context method beneath [WithRequestID] carries.
	RequestIDKey = "request_id"
)

// Remote is the client's address as a line carries it.
func Remote(addr string) slog.Attr { return slog.String(RemoteKey, addr) }

type requestKey struct{}

// WithRequestID binds a request's id onto ctx. An id that is not
// [ValidRequestID] is dropped, as an invalid trace id is: it is the caller's
// text, and the one route by which it reaches a line's structure.
func WithRequestID(ctx context.Context, id string) context.Context {
	if !ValidRequestID(id) {
		return ctx
	}
	return context.WithValue(ctx, requestKey{}, id)
}

// RequestIDFrom is the request id bound onto ctx, or "".
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestKey{}).(string)
	return id
}

// UnreadLevel is the level at which a read that failed is logged, made for whoever ctx is of:
// WARN, since a node that can't read its stores is one an operator should hear about, but
// DEBUG where whoever asked has gone, whose leaving ended the read and says nothing of the
// store. A browser gives up the reads it has under way with every page that is left.
//
// FOR A READ ALONE: a write that ended because its caller left is one that somebody lost.
func UnreadLevel(ctx context.Context) slog.Level {
	if errors.Is(ctx.Err(), context.Canceled) {
		return slog.LevelDebug
	}
	return slog.LevelWarn
}

// UnreadFaultLevel is [UnreadLevel] for a read whose failure is this node's own fault: ERROR in
// place of WARN, and DEBUG as there where whoever asked has gone.
func UnreadFaultLevel(ctx context.Context) slog.Level {
	if level := UnreadLevel(ctx); level < slog.LevelWarn {
		return level
	}
	return slog.LevelError
}

// ValidRequestID reports whether id is one token of 1 to 128 bytes of letters,
// digits and the punctuation a UUID, a trace id or base64 carries (`.`, `_`,
// `~`, `:`, `+`, `/`, `=`, `-`): no space, quote or control byte, so it reads
// the same in a text line as in the header it arrived in.
func ValidRequestID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, c := range []byte(id) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("._~:+/=-", c) >= 0:
		default:
			return false
		}
	}
	return true
}
