package jsprovision

import "strconv"

// EmptiedThrough is the metadata key of a stream that somebody had let go of what it held. Its value is the last
// message of that, by its sequence. The stream carries it since nothing else tells what was deleted from what was lost:
// its first sequence moves on past a file that a server lost as it does past one that was to go.
const EmptiedThrough = "crewlet.emptied_through"

// Emptied is the message through which the stream with metadata was to let go of all it held, 0 for none.
func Emptied(metadata map[string]string) uint64 {
	through, err := strconv.ParseUint(metadata[EmptiedThrough], 10, 64)
	if err != nil {
		return 0
	}
	return through
}

// MarkEmptied has metadata say that the stream lets go of all through the message through, or through a later one that it says already.
func MarkEmptied(metadata map[string]string, through uint64) {
	metadata[EmptiedThrough] = strconv.FormatUint(max(through, Emptied(metadata)), 10)
}
