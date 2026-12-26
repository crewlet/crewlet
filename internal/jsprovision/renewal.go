package jsprovision

// Renewals is the connection a read's requests go out on, as the client counts
// how often it was made anew after a drop (internal/queue/jetstream's queue
// reads nats.go's reconnect count).
//
// A REQUEST SENT BEFORE THE COUNT MOVED IS LOST. Its reply went with the old
// connection: the server drops what waits for a client it closed, and the
// entries a reply still being built would find it by. The client tells an open
// request nothing of an ordinary drop, so nothing else says so.
type Renewals interface {
	Renewals() uint64
}

// On is t for a read whose requests go out on conn: once conn was made anew,
// every request sent before that is lost, and the read asks again at once
// rather than a term later, which across a link is minutes for a reply of
// megabytes ([Timing.Arriving]). Its time for asking begins afresh; its ceiling
// and its caller's deadline stay as they were ([hedge]).
func (t Timing) On(conn Renewals) Timing {
	t.Renewals = conn
	return t
}

// renewals is the count of the connection t's reads go out on, and zero for one
// that names none.
func (t Timing) renewals() uint64 {
	if t.Renewals == nil {
		return 0
	}
	return t.Renewals.Renewals()
}
