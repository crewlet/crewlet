package jetstream

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/flock"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/words"
)

// ErrStoreUnwritable is a stream.store_dir the broker can't write its list of streams in.
//
// A member of a fleet that starts on one answers nearly every request for a stream or a
// consumer with "no leader", whichever member it was meant for (nats-server v2.15.4 refuses
// before it looks whether it leads), and the first answer is the one that counts. So the
// start tries the directory before anything joins ([takeStore]), and ends when the list
// stops while the member gets ready ([embeddedServer.awaitClusterReady]).
var ErrStoreUnwritable = errors.New("can't be written")

const (
	// trialFile is written and removed in each directory of the list. Never a name of
	// the server's own, whose vote and log are beside it.
	trialFile = "crewlet-trial.tmp"

	// trialBytes is a block of the usual file systems: a file of a few bytes can live in
	// its inode, and would pass on a volume with no room left.
	trialBytes = 4 << 10
)

// takeStore locks said's directory and tries it. A lock that can't be had where the directory
// can be written is the lock's own fault (its file is another user's, or the file system has no
// locks), and is told as that.
func takeStore(said storeSaid) (*flock.Lock, error) {
	lock, err := lockStoreDir(said.dir)
	if errors.Is(err, ErrStoreDirHeld) {
		return nil, err
	}
	tried := tryStore(said.dir)
	switch {
	case tried == nil && err == nil:
		return lock, nil
	case tried == nil:
		return nil, fmt.Errorf("lock stream.store_dir %s: %w", said.dir, err)
	case err == nil:
		lock.Release()
		err = tried
	}
	return nil, storeUnwritable(said, err)
}

// tryStore writes where the server of storeDir keeps its list of streams, as it does itself:
// a new file, synced. Only an error decides. A slow volume isn't a bad one, and one that
// hangs holds the start here, as it held the server's own recovery.
func tryStore(storeDir string) error {
	list := shortcopy.GroupDir(storeDir, shortcopy.ListGroup)
	tried := map[string]bool{}
	for _, dir := range []string{
		filepath.Join(storeDir, server.JetStreamStoreDir),
		list, filepath.Join(list, "msgs"), filepath.Join(list, "snapshots"),
	} {
		at, err := standing(storeDir, dir)
		if err == nil && !tried[at] {
			tried[at] = true
			err = tryDir(at)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// standing is dir, or on a first start the nearest directory above it that is there.
func standing(storeDir, dir string) (string, error) {
	for ; dir != storeDir; dir = filepath.Dir(dir) {
		_, err := os.Stat(dir)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	return storeDir, nil
}

func tryDir(dir string) error {
	name := filepath.Join(dir, trialFile)
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|os.O_SYNC, 0o600) //nolint:gosec // the node's own store directory
	if err != nil {
		return err
	}
	_, err = f.Write(make([]byte, trialBytes))
	return errors.Join(err, f.Close(), os.Remove(name))
}

// storeSaid is what is said of a store directory that can't be written.
type storeSaid struct {
	dir, self string
	// fleet is whether other members go on without this one.
	fleet bool
}

func storeOf(cfg Config, dir string, fleet bool) storeSaid {
	return storeSaid{dir: dir, self: cfg.ServerName, fleet: fleet}
}

// storeUnwritable is [ErrStoreUnwritable] for cause: what to do, and who goes on meanwhile.
func storeUnwritable(s storeSaid, cause error) error {
	return fmt.Errorf("stream.store_dir %s %w: %w. This node doesn't start on it. Look at its volume (is it full, "+
		"mounted read-only, or not this user's?); once it can be written, the node's next start goes through. %s",
		s.dir, ErrStoreUnwritable, cause, s.meanwhile())
}

// meanwhile is who goes on without this node.
func (s storeSaid) meanwhile() string {
	if !s.fleet {
		return "No other node holds its streams, so nothing runs until then: keep the directory, which has the only copy"
	}
	once, err := heldOnce(s.dir)
	alone, unread := shortcopy.HeldAlone(s.dir, s.self)
	switch err = cmp.Or(err, unread); {
	case err != nil:
		return fmt.Sprintf("Keep the directory: whether the fleet has another copy of what is in it can't be read (%v)", err)
	case len(once) > 0:
		return fmt.Sprintf("No other node has a copy of %s, so what needs that waits for this one: keep the directory",
			words.AndMore(once, 3))
	case len(alone) > 0:
		return fmt.Sprintf("This node may hold the only whole copy of %s, whose newest messages the others lack until "+
			"it is back: keep the directory", words.And(alone))
	}
	return "The fleet goes on without this node while most of its members are up"
}

// heldOnce is the streams, by name, that have one copy, the one in the store directory dir: AS ITS OWN
// FILES HAVE EACH, since a node's settings say nothing of a stream that is there. One whose other copies were
// still being made is among them.
func heldOnce(dir string) ([]string, error) {
	accounts, err := dirsIn(filepath.Join(dir, server.JetStreamStoreDir))
	if err != nil {
		return nil, err
	}
	var streams, once []string
	for _, account := range accounts {
		in, err := dirsIn(filepath.Join(account, "streams"))
		if err != nil {
			return nil, err
		}
		streams = append(streams, in...)
	}
	for _, stream := range streams {
		raw, err := os.ReadFile(filepath.Join(stream, server.JetStreamMetaFile)) //nolint:gosec // the node's own store directory
		if errors.Is(err, fs.ErrNotExist) {
			continue // One that was never finished, or is half removed.
		}
		var is struct {
			Copies int               `json:"num_replicas"`
			Marks  map[string]string `json:"metadata"`
		}
		if err = cmp.Or(err, json.Unmarshal(raw, &is)); err != nil {
			return nil, err
		}
		if jsprovision.Whole(is.Copies, is.Marks) <= 1 {
			once = append(once, filepath.Base(stream))
		}
	}
	slices.Sort(once)
	return once, nil
}

// dirsIn is the directories in the one at path, none where that isn't there.
func dirsIn(path string) ([]string, error) {
	entries, err := os.ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, filepath.Join(path, entry.Name()))
		}
	}
	return dirs, err
}
