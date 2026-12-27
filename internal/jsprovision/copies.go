package jsprovision

import "strconv"

// RefillCopies is the metadata key of a stream that keeps one copy fewer for a
// moment, while a member whose copy lost messages leaves its group and joins it
// anew (internal/shortcopy). Its value is how many copies the stream goes back
// to. The stream carries it, so that its leader can put the count back where the
// member that lowered it is gone.
const RefillCopies = "crewlet.refill_copies"

// mostCopies is nats-server's StreamMaxReplicas, which this package doesn't link.
const mostCopies = 5

// Copies is how many copies a stream promises to keep: its replica count, or the
// one it goes back to ([RefillCopies]). A node that judged the lowered count
// would refuse to start for the second it stands, and one that believed a mark no
// server could keep would refuse a healthy stream.
func Copies(replicas int, metadata map[string]string) int {
	back, err := strconv.ParseInt(metadata[RefillCopies], 10, 32)
	if err != nil || back < 1 || back > mostCopies {
		return replicas
	}
	return max(replicas, int(back))
}
