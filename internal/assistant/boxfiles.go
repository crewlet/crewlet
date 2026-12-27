package assistant

import (
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/provenance"
)

const (
	// boxFilesBytes is the most of its files that a conversation keeps: a few answers of a
	// megabyte ([exec.PreviewMaxResponseBytes]) and what was made of them.
	boxFilesBytes = 8 << 20

	// boxFilesHeld is the most that a node keeps of all its conversations: eight that kept
	// all they may, and hundreds as they mostly are.
	boxFilesHeld = 64 << 20

	// boxFilesKept is how long a conversation's files wait for its next question.
	boxFilesKept = time.Hour
)

// boxFiles is what the boxes of this node's conversations left, each for its
// conversation's next one.
//
// IN THIS PROCESS'S MEMORY ALONE, and for an hour: they are a working copy of what the
// person read, which the conversation's next answer can read again, so no record of the
// company's holds them, and a conversation that goes on at another node, or after a
// restart, begins with none.
type boxFiles struct {
	mu     sync.Mutex
	kept   map[uuid.UUID]*keptFiles
	held   int64
	closed bool
}

// leftFiles is what one run left.
type leftFiles struct {
	// archive is what a box unpacks, nil where there is nothing, and lost why there is
	// nothing though something was left.
	archive []byte
	lost    string
	// turn left it, having read words of outside and page ([turn.outside],
	// [turn.pageRead]), been told of told ([turn.told]) and read through apps.
	turn                uuid.UUID
	outside, page, told provenance.Source
	apps                []string
}

// keptFiles is a conversation's, until expiry drops it.
type keptFiles struct {
	leftFiles
	used   time.Time
	expiry *time.Timer
}

// of is what t's next run begins with.
//
// NOT WHAT THE PERSON MAY NO LONGER READ, the rule that an earlier message is held to
// ([holds]). And what a turn left that had read a web page is that turn's alone: the page's
// words may be in it, and to read them again would hold the next question's changes to what
// it names ([turn.onSubject]), for a file that its model may never open.
func (f *boxFiles) of(t *turn) leftFiles {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.kept[t.conversation]
	switch {
	case k == nil:
		return leftFiles{}
	case !holds(t.person, k.apps):
		f.dropLocked(t.conversation)
		return leftFiles{}
	case k.page != "" && k.turn != t.id:
		f.dropLocked(t.conversation)
		return leftFiles{lost: "it had read a web page, and the files of such an answer are not kept"}
	}
	k.used = time.Now()
	return k.leftFiles
}

// keep has what a run in b left as its conversation's, in the place of what was: nothing at
// all where it left nothing, or the conversation has been cleared since.
func (f *boxFiles) keep(b *turnBox, left leftFiles) {
	conversation := b.t.conversation
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropLocked(conversation)
	if f.closed || b.cleared || left.archive == nil && left.lost == "" {
		return
	}
	k := &keptFiles{leftFiles: left, used: time.Now()}
	k.expiry = time.AfterFunc(boxFilesKept, func() { f.expired(conversation, k) })
	if f.kept == nil {
		f.kept = map[uuid.UUID]*keptFiles{}
	}
	f.kept[conversation] = k
	f.held += int64(len(k.archive))
	for f.held > boxFilesHeld {
		oldest, since := conversation, k.used
		for id, other := range f.kept {
			if other.used.Before(since) {
				oldest, since = id, other.used
			}
		}
		f.dropLocked(oldest)
	}
}

// expired drops k, unless something newer is in its place.
func (f *boxFiles) expired(conversation uuid.UUID, k *keptFiles) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kept[conversation] == k {
		f.dropLocked(conversation)
	}
}

// clear forgets the files of a conversation for good: what the run that is in b, nil for
// none, still leaves goes with them.
func (f *boxFiles) clear(conversation uuid.UUID, b *turnBox) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b != nil {
		b.cleared = true
	}
	f.dropLocked(conversation)
}

func (f *boxFiles) dropLocked(conversation uuid.UUID) {
	if k := f.kept[conversation]; k != nil {
		k.expiry.Stop()
		f.held -= int64(len(k.archive))
		delete(f.kept, conversation)
	}
}

// close drops them all, and keeps none that a run still ending leaves.
func (f *boxFiles) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	for id := range f.kept {
		f.dropLocked(id)
	}
}
