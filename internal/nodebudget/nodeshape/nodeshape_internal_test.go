package nodeshape

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/store"
)

// THE EXECUTOR'S POOLS A NODE KEEPS BESIDE GITLET FOLLOW ITS ROLES: one
// running seats hosts their boxes, collecting at its turns (node.max_concurrent)
// and reading them for its peers at BoxReadsHeld; one serving ingress answers
// people's transcript reads, with seats or without.
//
// Mutations, each red: hosting boxes whatever the roles, or on ingress rather
// than seats; reading for people on seats rather than ingress; the default
// turns whatever node.max_concurrent says.
func TestTheExecutorsPoolsANodeKeepsFollowItsRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		roles         []string
		maxConcurrent int
		want          executor.NodeWork
	}{
		{[]string{"seats", "gitlet"}, 0, executor.NodeWork{Boxes: true, Turns: node.DefaultMaxConcurrent,
			PeerReads: BoxReadsHeld, ObjectBuffers: natsobj.BufferBytes}},
		{[]string{"data", "ingress", "gitlet"}, 0,
			executor.NodeWork{PersonReads: true, ObjectBuffers: natsobj.BufferBytes}},
		{[]string{"data", "seats", "ingress", "gitlet"}, 7, executor.NodeWork{Boxes: true, Turns: 7,
			PeerReads: BoxReadsHeld, PersonReads: true, ObjectBuffers: natsobj.BufferBytes}},
		{[]string{"gitlet"}, 7, executor.NodeWork{ObjectBuffers: natsobj.BufferBytes}},
	} {
		boot := &config.Bootstrap{}
		boot.Node.Roles, boot.Node.MaxConcurrent = tc.roles, tc.maxConcurrent
		if got := Work(boot.Profile("node-a"), boot, itsOwn(boot)); got != tc.want {
			t.Errorf("roles %v, node.max_concurrent %d: the node runs %+v of the executor's pools, want %+v",
				tc.roles, tc.maxConcurrent, got, tc.want)
		}
	}
}

// itsOwn is the one store that boot names.
func itsOwn(boot *config.Bootstrap) []config.StoreObjects {
	return []config.StoreObjects{boot.Store.Objects}
}

// EVERY NODE COUNTS THE BUFFERS OF EACH STORE THAT THE COMPANY'S FILES MAY BE IN,
// whatever its roles and its own file: a bucket's part buffers, and the broker's put
// buffers and window. A node running seats keeps memory for sealing and restoring
// boxes once one of them is a bucket.
//
// Mutations, each red: count none, or the first alone; count the s3 figure on the
// broker's backend, or the broker's on a bucket; go by what the node's file names; seal
// boxes only where files go into a bucket first.
func TestEveryNodeCountsTheBuffersOfEachStoreItsFilesMayBeIn(t *testing.T) {
	t.Parallel()
	nats, bucket := config.StoreObjects{Backend: config.ObjectBackendNATS}, config.StoreObjects{Backend: config.ObjectBackendS3}
	for name, tc := range map[string]struct {
		files []config.StoreObjects
		want  int64
		seals bool
	}{
		"nothing named":              {[]config.StoreObjects{{}}, natsobj.BufferBytes, false},
		"the broker":                 {[]config.StoreObjects{nats}, natsobj.BufferBytes, false},
		"a bucket":                   {[]config.StoreObjects{bucket}, s3obj.BufferBytes, true},
		"from the broker to one":     {[]config.StoreObjects{bucket, nats}, s3obj.BufferBytes + natsobj.BufferBytes, true},
		"from a bucket to the first": {[]config.StoreObjects{nats, bucket}, s3obj.BufferBytes + natsobj.BufferBytes, true},
		"from a bucket to another":   {[]config.StoreObjects{bucket, bucket}, 2 * s3obj.BufferBytes, true},
	} {
		for _, roles := range [][]string{{"gitlet"}, {"data", "ingress"}, {"seats"}} {
			boot := &config.Bootstrap{}
			boot.Node.Roles, boot.Store.Objects.Backend = roles, config.ObjectBackendS3
			got := Work(boot.Profile("node-a"), boot, tc.files)
			if got.ObjectBuffers != tc.want || got.ObjectBuffers == 0 {
				t.Errorf("%s: roles %v count %d bytes of object buffers, want %d", name, roles, got.ObjectBuffers, tc.want)
			}
			if want := tc.seals && got.Boxes; got.Archives != want {
				t.Errorf("%s: roles %v seal boxes: %v, want %v", name, roles, got.Archives, want)
			}
		}
	}
}

// A NODE THAT COPIES ITS BACKUPS TO A BUCKET COUNTS WHAT THEY HOLD ON THE WAY, beside
// its object store's: one that names none, takes none or holds none counts nothing.
//
// Mutations, each red: leave it out; count it wherever a bucket is named.
func TestANodeCountsTheCopiesItMakesOfItsBackups(t *testing.T) {
	t.Parallel()
	off := false
	named := config.BackupOffsite{S3: config.S3Bucket{Bucket: "acme-backups", Region: "eu-west-1"}}
	for name, tc := range map[string]struct {
		roles  []string
		backup config.Backup
		want   int64
	}{
		"a bucket named":         {nil, config.Backup{Offsite: named}, s3obj.OneUploadBytes},
		"none":                   {nil, config.Backup{}, 0},
		"no schedule":            {nil, config.Backup{Enabled: &off, Offsite: named}, 0},
		"a node with no company": {[]string{"seats"}, config.Backup{Offsite: named}, 0},
	} {
		boot := &config.Bootstrap{Backup: tc.backup}
		boot.Node.Roles = tc.roles
		if got := Work(boot.Profile("node-a"), boot, itsOwn(boot)).ObjectBuffers; got != natsobj.BufferBytes+tc.want {
			t.Errorf("%s: %d bytes beside the object store's, want %d", name, got-natsobj.BufferBytes, tc.want)
		}
	}
}

// A LIMIT ON A NODE'S BOXES MOVES NO LINE OF ITS MEMORY: node.boxes says when a run
// may start, and what it leaves is for what else the machine runs, so the engine's
// readings and Gitlet's lanes never grow into it.
//
// Mutation: hold the boxes' line to node.boxes.max_memory_mib.
func TestALimitOnItsBoxesMovesNoLineOfANode(t *testing.T) {
	t.Parallel()
	lines := func(limit config.NodeBoxes) nodebudget.Lines {
		boot := &config.Bootstrap{}
		boot.Node.Boxes = limit
		n := Node(boot.Profile("node-a"), boot, itsOwn(boot), 4)
		n.Runs = claudeDirect
		return n.WithSets(32*gibi, 4, 0)
	}
	free, held := lines(config.NodeBoxes{}), lines(config.NodeBoxes{MaxCores: 1, MaxMemoryMiB: 2048})
	if free.Boxes == 0 || held != free {
		t.Errorf("node.boxes of one core and 2 GiB keeps lines %+v, want what an unset one keeps, %+v", held, free)
	}
}

// A NODE'S STORE KEEPS THE CONNECTIONS ITS FILES OPEN: its readers, by its cores
// where store.max_open_conns is unset, on both files of a data node with a
// writer for each state log, and on its own file alone without `data`.
//
// Mutations, each red: count the logs on a node without data; read the
// machine's cores; ignore store.max_open_conns.
func TestANodesConnectionsFollowItsRolesAndCores(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		roles         []string
		cores, set    int
		readers, logs int
	}{
		{nil, 2, 0, store.MinReaderConns, StateLogs},
		{nil, 64, 0, 64, StateLogs},
		{nil, 64, 3, 3, StateLogs},
		{[]string{"seats"}, 64, 0, 64, 0},
	} {
		boot := &config.Bootstrap{}
		boot.Node.Roles, boot.Store.MaxOpenConns = tc.roles, tc.set
		want := store.Options{MaxOpenConns: tc.readers}.NodeConnections(tc.logs)
		if got := Node(boot.Profile("node-a"), boot, itsOwn(boot), tc.cores).Conns; got != want {
			t.Errorf("roles %v on %d cores, store.max_open_conns %d: %d connections, want %d", tc.roles, tc.cores,
				tc.set, got, want)
		}
	}
}

// A MAIL SERVER WITH THE MEMORY THAT THE REFERENCE GIVES IT HAS ROOM FOR ITS EMAIL, AND ONE WITH A
// MEBIBYTE LESS HAS NOT, by the line that such a node keeps for two models with so many checks at once. A
// pod keeps other lines than a machine, and crewlet-operator sizes its own by these.
//
// Mutations, each red: count one of the two models; leave out the processes that open the emails; reckon
// a pod as a machine.
func TestTheReferencesMailServersHaveRoomForTheirEmail(t *testing.T) {
	t.Parallel()
	inPod := shape{roles: []string{"data", "ingress", "mail", "seats", "workers"}, pod: true}
	for says, s := range map[string]shape{
		"`data` and `mail`": {roles: []string{"data", "mail"}},
		"The same roles in a pod, with every run in a `kubernetes` box": inPod,
		"That one with its files on `s3`":                               inPod.onS3(),
	} {
		_, row, _ := strings.Cut(MemoryReference(), "| "+says+" | ")
		row, _, _ = strings.Cut(row, " |\n")
		figures := strings.Split(row, " | ")
		if len(figures) != 3 {
			t.Fatalf("the reference says of %s %q, want what it needs at one, two and four checks at once", says, row)
		}
		for i, atOnce := range []int{1, 2, 4} {
			least, err := strconv.ParseInt(strings.NewReplacer(" ", "", "MiB", "").Replace(figures[i]), 10, 64)
			if err != nil {
				t.Fatalf("%q is no figure: %v", figures[i], err)
			}
			c := &config.Company{Email: config.Email{Checks: config.EmailChecks{Model: "one", SecondModel: "two"}}}
			c.Providers.LLM = map[string]config.LLMProvider{"one": {MaxConcurrent: atOnce}, "two": {MaxConcurrent: atOnce}}
			n := s.budget()
			n.Email = nodebudget.EmailLine(c)
			if got := fmt.Sprint(n.Holds(least*mebi), n.Holds((least-1)*mebi)); got != "true false" {
				t.Errorf("%s, %d checks at once, %d MiB and one less: it has room %s, want true false", says, atOnce, least, got)
			}
		}
	}
}
