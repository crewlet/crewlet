package jetstream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"sync"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/textcut"
)

// ErrBrokerRelease is the refusal of an external NATS server of a release this
// node does not run on — see [releaseFloors].
var ErrBrokerRelease = errors.New("jetstream: an external NATS server must run " +
	releasesNeeded)

// releasesNeeded is [releaseFloors] in an operator's words.
const releasesNeeded = "2.14.10 or a later 2.14 release, or 2.15.3 or newer"

// releaseFloors is the first release of each nats-server line a node runs on,
// oldest line first; a line newer than the last is admitted whole.
//
// AN OLDER ONE DELETES ITS COPY OF A STREAM that fails to open at a restart,
// for which one block file it cannot read is enough: it stops the stream with
// the delete flag set, which removes its directory (server/stream.go,
// addStream; nats-server#8844). On a single server that was the only copy, and
// the next node to boot is given a new, empty stream without an error. The fix
// reached both lines, so one number cannot say it: 2.15.0 to 2.15.2 are newer
// than 2.14.10 and delete.
var releaseFloors = []release{{2, 14, 10, false}, {2, 15, 3, false}}

// release is a nats-server release as its INFO announces it. pre says it
// carries a pre-release suffix ("2.15.3-RC.1"), which semver orders before the
// release it names: the first candidate of 2.15.3 still deleted.
type release struct {
	major, minor, patch int
	pre                 bool
}

// announcedRelease is the version an INFO carries: a semantic version, whose
// build metadata ("+...") says nothing about its order.
var announcedRelease = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(
		`^([0-9]{1,6})\.([0-9]{1,6})\.([0-9]{1,6})(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
})

// parseRelease reads an announced version, and reports whether it is one.
func parseRelease(announced string) (release, bool) {
	m := announcedRelease().FindStringSubmatch(announced)
	if m == nil {
		return release{}, false
	}
	var r release
	for i, field := range []*int{&r.major, &r.minor, &r.patch} {
		// Six digits at most, so it cannot fail.
		*field, _ = strconv.Atoi(m[i+1])
	}
	r.pre = m[4] != ""
	return r, true
}

// supported reports whether r is at or past its own line's floor, or of a
// line newer than every one that has a floor.
func (r release) supported() bool {
	for _, floor := range releaseFloors {
		if r.major == floor.major && r.minor == floor.minor {
			return r.patch > floor.patch || (r.patch == floor.patch && !r.pre)
		}
	}
	newest := releaseFloors[len(releaseFloors)-1]
	return r.major > newest.major || (r.major == newest.major && r.minor > newest.minor)
}

// runsASupportedRelease refuses a server by the version it announced; server
// is [serverOf]'s name for it. A version nobody can read is a refusal that
// says so, never a pass: which streams that server keeps cannot be told.
func runsASupportedRelease(server, announced string) error {
	r, ok := parseRelease(announced)
	switch {
	case !ok:
		return fmt.Errorf("%w: %s announces the version %q, which this node cannot read as "+
			"one, so whether that server keeps a stream it fails to open cannot be told: run "+
			"a released NATS server on every server of that cluster",
			ErrBrokerRelease, server, textcut.Ellipsis(announced, 64))
	case !r.supported():
		return fmt.Errorf("%w: %s runs %s, which deletes its copy of a whole stream when it "+
			"cannot read one of that stream's files at a restart, the only copy where one "+
			"server holds it: upgrade every server of that cluster",
			ErrBrokerRelease, server, announced)
	}
	return nil
}

// requiresASupportedRelease is [runsASupportedRelease] over the INFO line the
// dial read (info), which [requiresAuthentication] has already read as one.
func requiresASupportedRelease(server string, info []byte) error {
	var announced struct {
		Version string `json:"version"`
	}
	// An INFO that does not parse announces no version, which is refused.
	_ = json.Unmarshal(bytes.TrimPrefix(info, []byte("INFO ")), &announced)
	return runsASupportedRelease(server, announced.Version)
}

// serverVersionKey is the metadata a server from 2.11 adds to every stream it
// describes: its own version, not the stream's.
const serverVersionKey = "_nats.ver"

// nameHolder logs, once for each server and version, that the leader of a
// running stream is of a release a dial refuses. The dial sees one server of
// the cluster, and only a leaf node where one stands between; this sees each
// server that leads a stream this node looks up at its start.
//
// A LOG LINE AND NOT A REFUSAL: while a cluster is upgraded one server at a
// time, some stream's leader is nearly always an old one, and refusing would
// keep every node down until the last is done.
func (q *Queue) nameHolder(stream string, set jsapi.Settings) {
	// A server in no cluster names itself; a member that names none leads nothing.
	leader := set.Leader
	if q.cfg.URL == "" || leader == "" {
		return
	}
	server := fmt.Sprintf("the server %q, which leads the stream %q,", leader, stream)
	announced, says := set.Config.Metadata[serverVersionKey]
	err := runsASupportedRelease(server, announced)
	if !says {
		err = fmt.Errorf("%w: %s says no version of its own, as none before 2.11 does: "+
			"upgrade every server of that cluster", ErrBrokerRelease, server)
	}
	if err == nil {
		return
	}
	if _, named := q.holders.LoadOrStore([2]string{leader, announced}, true); named {
		return
	}
	q.log.Error("jetstream_server_release_unsupported",
		"server", leader, "stream", stream,
		"version", textcut.Ellipsis(announced, 64), "needed", releasesNeeded, "error", err)
}
