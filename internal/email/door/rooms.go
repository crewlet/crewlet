package door

import (
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/email"
)

const (
	// roomTime is how long an answer to whether somebody has room holds for everybody who names
	// him. A client can name a thousand on a connection without sending a text, and the book
	// takes some milliseconds for each. Whoever hears "later" comes again after a minute at the
	// earliest, and the text is asked about anew, so nobody loses anything by it.
	roomTime = 10 * time.Second
	// maxRooms is how many answers are kept. Behind that they are forgotten, and asked for once
	// more. Few companies have as many agents.
	maxRooms = 1_000
)

// rooms are the answers of late to whether an email to somebody has room.
type rooms struct {
	mu   sync.Mutex
	kept map[email.Target]*room
}

// room is one of them.
type room struct {
	said    chan struct{} // closed once the two below stand
	verdict verdict
	until   time.Time // zero as long as somebody asks
}

// of is whether there is room for to, as it was said a moment ago, or else as ask says now.
// Whoever wants to know that meanwhile waits for the same answer.
func (r *rooms) of(to email.Target, ask func() verdict) verdict {
	r.mu.Lock()
	one := r.kept[to]
	if one != nil && (one.until.IsZero() || time.Now().Before(one.until)) {
		r.mu.Unlock()
		<-one.said
		return one.verdict
	}
	if r.kept == nil || len(r.kept) >= maxRooms {
		r.kept = map[email.Target]*room{}
	}
	one = &room{said: make(chan struct{})}
	r.kept[to] = one
	r.mu.Unlock()

	// This is what stands where ask panics, and for nobody but those who wait.
	v, until := verdict{Outcome: LaterFault}, time.Now()
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		one.verdict, one.until = v, until
		close(one.said)
	}()
	v = ask()
	until = time.Now().Add(roomTime)
	return v
}
