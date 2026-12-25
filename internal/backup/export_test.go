package backup

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/objstore"
)

// SetupClient is conn's client for what a case makes and reads around the code it tests. A
// request on a context with no deadline gets a minute, not the client's 5 s, which a loaded
// machine passes: its limit is there to end a hang.
func SetupClient(t testing.TB, conn *nats.Conn) jetstream.JetStream {
	t.Helper()
	js, err := jetstream.New(conn, jetstream.WithDefaultTimeout(time.Minute))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return js
}

// SetReferenceTables has s read its copies against tables rather than
// references.All — for a case declaring a table no migration creates, which
// the one list may never hold.
func SetReferenceTables(s *Service, tables []objstore.ReferenceTable) { s.tables = tables }

// SetPageObserver has s call fn after each read of a copy's references, so a
// case can count how the copy is walked.
func SetPageObserver(s *Service, fn func()) { s.pageRead = fn }

// SetDeferredPageObserver has s call fn after each read of the records a
// copy's appliers deferred, with how many records the read answered.
func SetDeferredPageObserver(s *Service, fn func(rows int)) { s.deferredRead = fn }

// SetVolumeFree has s read what a volume has free from fn rather than from the
// volume, so a case can state the room a backup is weighed against.
func SetVolumeFree(s *Service, fn func(dir string) (int64, error)) { s.volumeFree = fn }

// SetSameVolume has s judge whether two directories share a disk by fn, so a
// case can state where the backup and the node's own files are.
func SetSameVolume(s *Service, fn func(a, b string) bool) { s.sameVolume = fn }

// StopTest asks the test restore that is running to end, as a backup that begins
// does.
func StopTest(s *Service) { s.testing.Load().stop(ErrBackupRunning) }

// OpenRoom is what a test restore wants free beside the copy it opens.
const OpenRoom = openRoom

// NodeReserve is what a backup leaves free on a disk the node writes to itself.
const NodeReserve = nodeReserve

// DeferredPage is how many deferred records one read of a copy takes.
const DeferredPage = deferredPage

// The bounds the backup's reads of the store are held to, for the cases that
// measure them.
const (
	FetchConcurrency       = backupFetchConcurrency
	StreamCheckConcurrency = streamCheckConcurrency
)

// FetchAttempts is how many times a backup asks the store about one object
// before a failure that is not definite refuses it.
const FetchAttempts = fetchAttempts

// Unverified is the backup in dir as m describes it, without [Verify]: for the
// cases about the stream protocol alone, whose backups carry no store estate.
func Unverified(dir string, m Manifest) Verified { return Verified{dir: dir, manifest: m} }

// PieceBytes has o cut a file into pieces of n bytes, a size a case can afford.
func PieceBytes(o *Offsite, n int64) { o.piece = n }
