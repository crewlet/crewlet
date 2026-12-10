package metaterm

// inventory is the requests the gate counts that #2482's series has not yet
// given a verdict, by file. IT ONLY SHRINKS: each piece of the series takes a
// package's entries out as it gives each request a term's helper or a
// [Marker], and the gate refuses a count above or below its entry, so a new
// request cannot hide in an old one's place and a fixed one cannot leave its
// entry behind.
var inventory = map[string]int{
	// queue/jetstream (piece 3).
	"internal/queue/jetstream/attach.go":       1,
	"internal/queue/jetstream/copyread.go":     2,
	"internal/queue/jetstream/datapath.go":     1,
	"internal/queue/jetstream/deadletter.go":   1,
	"internal/queue/jetstream/domainlog.go":    4,
	"internal/queue/jetstream/embedded.go":     3,
	"internal/queue/jetstream/failuremarks.go": 1,
	"internal/queue/jetstream/peer.go":         6,
	"internal/queue/jetstream/pullrequest.go":  1,
	"internal/queue/jetstream/queue.go":        3,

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
