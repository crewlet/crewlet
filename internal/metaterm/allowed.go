package metaterm

// inventory is the requests the gate counts that #2482's series has not yet
// given a verdict, by file. IT ONLY SHRINKS: each piece of the series takes a
// package's entries out as it gives each request a term's helper or a
// [Marker], and the gate refuses a count above or below its entry, so a new
// request cannot hide in an old one's place and a fixed one cannot leave its
// entry behind.
var inventory = map[string]int{
	// objstore/natsobj and learning/memsync (piece 4).
	"internal/learning/memsync/replay.go":  1,
	"internal/learning/memsync/sync.go":    2,
	"internal/objstore/natsobj/natsobj.go": 10,
	"internal/objstore/natsobj/put.go":     1,

	// engine and backup (piece 5).
	"internal/backup/replay.go":         1,
	"internal/backup/restorestreams.go": 1,
	"internal/backup/streams.go":        2,
	"internal/engine/restore.go":        3,
}
