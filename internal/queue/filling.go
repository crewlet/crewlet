package queue

// A DRAIN ENDS AT ITS BYTES AS AT ITS COUNT: events are taken in order until the
// next one would pass either, and nothing behind that one is taken, not even one
// that would fit, so within a mailbox nothing overtakes what was put off. Both
// backends decide by [Filling], and so does what joins a drain later
// ([Dispatch.Join]).

// MaxDrainBytes is the most a drain's events encode to together, and so the most
// one turn is asked with. EIGHT MIB, the largest single event ([MaxPayloadBytes]):
// under it one event alone would pass the bound, and nothing downstream has a use
// for more. Counted on the wire, where an escaped character is never shorter than
// in the text.
const MaxDrainBytes = MaxPayloadBytes

// Filling is what one drain has taken and may still take. Not safe for
// concurrent use.
type Filling struct {
	maxBatch, count, bytes int
	// took is an event having been taken, which the first always is: held to the
	// bytes, one larger than what a drain in progress leaves would never be.
	took, full bool
}

// NewFilling is an empty drain of at most maxBatch events.
func NewFilling(maxBatch int) *Filling { return &Filling{maxBatch: maxBatch} }

// Limit replaces the most events the drain takes, for options read once its
// first one is in hand ([BatchOptions]).
func (f *Filling) Limit(maxBatch int) { f.maxBatch = maxBatch }

// Room is how many more events the drain takes, none once it is full, and how
// many bytes of them.
func (f *Filling) Room() (events, bytes int) {
	bytes = max(MaxDrainBytes-f.bytes, 0)
	if f.full || f.count >= f.maxBatch || f.took && bytes == 0 {
		return 0, 0
	}
	return f.maxBatch - f.count, bytes
}

// Takes reports whether the drain takes an event of size bytes, and counts it.
// owed is what else is still to come of the failed batches the drain holds one
// of, and of the event's own: room kept free, or a batch that was one turn would
// come back as two. The first refusal fills the drain.
func (f *Filling) Takes(size, owed int) bool {
	if events, bytes := f.Room(); events == 0 || f.took && size+owed > bytes {
		f.full = true
		return false
	}
	f.add(size)
	return true
}

// Returns is [Filling.Takes] for one more of a failed batch the drain holds one
// of, which goes into the room kept for it though the drain is full.
func (f *Filling) Returns(size int) bool {
	if f.count >= f.maxBatch || f.bytes+size > MaxDrainBytes {
		f.full = true
		return false
	}
	f.add(size)
	return true
}

func (f *Filling) add(size int) {
	f.took = true
	f.count++
	f.bytes += size
}

// Close fills the drain: a broker held back its next event, which did not fit.
func (f *Filling) Close() { f.full = true }
