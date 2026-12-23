package jsprovision

import "strconv"

// RefillCopies is the metadata key of a stream that keeps one copy fewer for a
// moment, while a member whose copy lost messages leaves its group and joins it
// anew (internal/shortcopy). Its value is how many copies the stream goes back
// to. The stream carries it, so that its leader can put the count back where the
// member that lowered it is gone.
const RefillCopies = "crewlet.refill_copies"

// Copies is how many copies a stream promises to keep: its replica count, or the
// one it goes back to ([RefillCopies]). A node that judged the lowered count
// would refuse to start for the second it stands.
func Copies(replicas int, metadata map[string]string) int {
	if back, err := strconv.Atoi(metadata[RefillCopies]); err == nil {
		return max(replicas, back)
	}
	return replicas
}
