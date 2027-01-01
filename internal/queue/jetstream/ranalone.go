package jetstream

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/words"
)

// ErrStoreRanAlone is a stream.store_dir with streams whose server last ran alone, on a member of a cluster.
//
// A cluster goes by its own list of streams. What it doesn't know there, nats-server v2.15.4 deletes 30 s after it has
// read the list (checkForOrphans), and where a member asks for a stream of the same name first, as every engine does
// when it starts, an empty copy may lead the new one. What it does know, of a store that was a member's before, it
// takes for the copy that member left: what was written alone stays in it under the numbers of other messages, and
// every copy is called current. So the start is refused before the server sees the directory.
var ErrStoreRanAlone = errors.New("holds streams of a server that ran alone")

// aloneFile, in a store directory, says that its server last ran alone. It is written before that server starts, so
// that none runs without it.
const aloneFile = "ran-alone"

// startsAlone marks dir for a server that runs alone.
func startsAlone(dir string) error {
	err := hostbox.ReplaceFile(filepath.Join(dir, aloneFile), strings.NewReader("This server last ran alone. Crewlet keeps this file.\n"))
	if err == nil {
		err = hostbox.SyncDir(dir)
	}
	if err != nil {
		return fmt.Errorf("stream.store_dir %s: note that its server runs alone: %w", dir, err)
	}
	return nil
}

// startsInCluster refuses dir to a member of a cluster where a server that ran alone left streams, and takes the mark
// off one that it left without any.
func startsInCluster(dir string) error {
	mark := filepath.Join(dir, aloneFile)
	switch _, err := os.Stat(mark); {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("stream.store_dir %s: whether its server ran alone can't be read: %w", dir, err)
	}
	streams, err := streamsIn(dir)
	if err != nil {
		return fmt.Errorf("stream.store_dir %s: whether it holds streams can't be read: %w", dir, err)
	}
	if len(streams) > 0 {
		return ranAlone(dir, streams)
	}
	if err = os.Remove(mark); err == nil {
		err = hostbox.SyncDir(dir)
	}
	if err != nil {
		return fmt.Errorf("stream.store_dir %s: take off the note that its server ran alone: %w", dir, err)
	}
	return nil
}

// ranAlone is [ErrStoreRanAlone] for dir, with what to do. A server that was never a member has the only copy of its
// company. One that was may have its cluster to go back to, or be ALL THAT IS LEFT OF IT, where new servers beside it hold
// nothing to copy: its directory looks the same, so it is told both, and when which of them holds.
func ranAlone(dir string, streams []string) error {
	names := make([]string, 0, len(streams))
	for _, stream := range streams {
		names = append(names, filepath.Base(stream))
	}
	slices.Sort(names)
	const several = "back it up, and restore the backup onto all servers of the new cluster at once"
	way := "To run on several nodes, start it like that, " + several
	if _, err := os.Stat(shortcopy.GroupDir(dir, shortcopy.ListGroup)); err == nil {
		way = "If the cluster it was in still runs, give it a new stream.store_dir and a new store.replicated_path, and leave " +
			"store.path as it is: it copies what the others hold. Keep the old ones, which alone have what it did alone. If this " +
			"server is all that is left of that cluster, it has the only copy of the company: start it alone, " + several +
			" to run on several nodes"
	}
	return fmt.Errorf("stream.store_dir %s %w (%s), and a cluster would lose or mix up what is in them. This node doesn't "+
		"start on it as a member, and has changed nothing there. To go on alone, take stream.cluster and stream.replicas "+
		"out of its file again. %s. See docs/guides/fleet.md, From one node to several",
		dir, ErrStoreRanAlone, words.AndMore(names, 3), way)
}

// streamsIn is the directory of each stream in the store directory dir, less one that its server was deleting when it stopped: the name has a
// dot in front then, and the next server that starts there removes it (nats-server v2.15.4, filestore.go Delete).
func streamsIn(dir string) ([]string, error) {
	accounts, err := dirsIn(filepath.Join(dir, server.JetStreamStoreDir))
	if err != nil {
		return nil, err
	}
	var streams []string
	for _, account := range accounts {
		in, err := dirsIn(filepath.Join(account, "streams"))
		if err != nil {
			return nil, err
		}
		streams = append(streams, slices.DeleteFunc(in, func(stream string) bool { return strings.HasPrefix(filepath.Base(stream), ".") })...)
	}
	return streams, nil
}
