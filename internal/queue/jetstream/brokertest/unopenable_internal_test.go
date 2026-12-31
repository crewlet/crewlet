package brokertest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
)

// WHAT IS MADE UNOPENABLE IS MISSING AT NO INSTANT, a directory or a file, as it goes and
// as it comes back: a server that reads just then takes "not exist" for a lost block.
//
// Mutation: rename the name aside and then link it, or remove the link and then rename
// it back, and both go red.
func TestWhatIsMadeUnopenableIsNeverMissing(t *testing.T) {
	t.Parallel()
	for kind, put := range map[string]func(name string) error{
		"a directory": func(name string) error { return os.Mkdir(name, 0o700) },
		"a file":      func(name string) error { return os.WriteFile(name, []byte("kept"), 0o600) },
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			name := filepath.Join(t.TempDir(), "msgs")
			if err := put(name); err != nil {
				t.Fatalf("put %s there: %v", kind, err)
			}
			was, err := os.Stat(name)
			if err != nil {
				t.Fatalf("look at %s: %v", kind, err)
			}
			var stop atomic.Bool
			defer stop.Store(true)
			var looks, missing atomic.Int64
			watched := make(chan struct{})
			go func() {
				defer close(watched)
				for !stop.Load() {
					if _, err := os.Lstat(name); errors.Is(err, fs.ErrNotExist) {
						missing.Add(1)
					}
					looks.Add(1)
				}
			}()
			// A GAP IS MICROSECONDS WIDE, so it is gone through often enough to be seen.
			for range 500 {
				before := looks.Load()
				mend := loop(t, name)
				if _, err := os.ReadDir(name); err == nil || errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s set aside opens with %v, want an error other than \"not exist\"", kind, err)
				}
				mend()
				for looks.Load() == before { // LOOKED AT IN EACH ROUND, or it shows nothing
					runtime.Gosched()
				}
			}
			stop.Store(true)
			<-watched
			if n := missing.Load(); n != 0 {
				t.Errorf("%s was missing at %d of %d looks, want none", kind, n, looks.Load())
			}
			if now, err := os.Stat(name); err != nil || !os.SameFile(was, now) {
				t.Errorf("%s once mended is another (%v)", kind, err)
			}
			if _, err := os.Lstat(name + ".aside"); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the link is still beside %s: %v", kind, err)
			}
		})
	}
}

// A STREAM THAT IS JUST BEING EMPTIED HAS NO BLOCK, which is an answer: a case that waits for a block to go asks again and
// again, and can ask in the instant in which the old messages are moved away and what is left is not in their place yet.
//
// Mutation: want the directory of the stream's messages there.
func TestAStreamThatIsBeingEmptiedHasNoBlock(t *testing.T) {
	t.Parallel()
	store := t.TempDir()
	stream := filepath.Join(store, "jetstream", "$G", "streams", "MAIL")
	if err := errors.Join(os.MkdirAll(filepath.Join(stream, "__msgs__"), 0o700), os.Mkdir(filepath.Join(stream, "__new_msgs__"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if HasBlock(t, store, "MAIL", 1) {
		t.Error("a block is found where no message is")
	}
}
