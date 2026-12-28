package jsprovision

import "strconv"

// RefillCopies is the metadata key of a stream that keeps one copy fewer for a
// moment, while a member whose copy lost messages leaves its group and joins it
// anew (internal/shortcopy). Its value is how many copies the stream goes back
// to. The stream carries it, so that its leader can put the count back where the
// member that lowered it is gone.
const RefillCopies = "crewlet.refill_copies"

// WholeCopies is the metadata key of a stream that is being given more copies. Its
// value is how many it surely has until each of the others holds all that it has. The
// write that raises the count carries it, so that nobody takes the count for copies
// that are there, however whoever raised it ends.
const WholeCopies = "crewlet.whole_copies"

// mostCopies is nats-server's StreamMaxReplicas, which this package doesn't link.
const mostCopies = 5

// Copies is how many copies a stream promises to keep: its replica count, or the
// one it goes back to ([RefillCopies]). A node that judged the lowered count
// would refuse to start for the second it stands, and one that believed a mark no
// server could keep would refuse a healthy stream.
func Copies(replicas int, metadata map[string]string) int {
	return max(replicas, marked(metadata, RefillCopies, replicas))
}

// Whole is how many copies a stream surely has: those it promises ([Copies]), or fewer
// while the rest are being made ([WholeCopies]).
func Whole(replicas int, metadata map[string]string) int {
	copies := Copies(replicas, metadata)
	return min(copies, marked(metadata, WholeCopies, copies))
}

// marked is the count that key marks in metadata, or without where none could be a stream's.
func marked(metadata map[string]string, key string, without int) int {
	count, err := strconv.ParseInt(metadata[key], 10, 32)
	if err != nil || count < 1 || count > mostCopies {
		return without
	}
	return int(count)
}
