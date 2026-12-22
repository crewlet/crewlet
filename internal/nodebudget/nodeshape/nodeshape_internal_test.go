package nodeshape

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/node"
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
		if got := Work(boot.Profile("node-a"), boot); got != tc.want {
			t.Errorf("roles %v, node.max_concurrent %d: the node runs %+v of the executor's pools, want %+v",
				tc.roles, tc.maxConcurrent, got, tc.want)
		}
	}
}

// EVERY NODE COUNTS ITS OBJECT STORE'S BUFFERS, its backend's own figure:
// the s3 backend's part buffers on a node whose files are in a bucket, the
// broker's put buffers and window elsewhere, whatever its roles.
//
// Mutations, each red: count none, count the s3 figure on the broker's
// backend, or the broker's on a bucket.
func TestEveryNodeCountsItsObjectStoresBuffers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		backend config.ObjectBackend
		want    int64
	}{
		{"", natsobj.BufferBytes},
		{config.ObjectBackendNATS, natsobj.BufferBytes},
		{config.ObjectBackendS3, s3obj.BufferBytes},
	} {
		for _, roles := range [][]string{{"gitlet"}, {"data", "ingress"}, {"seats"}} {
			boot := &config.Bootstrap{}
			boot.Node.Roles, boot.Store.Objects.Backend = roles, tc.backend
			if got := Work(boot.Profile("node-a"), boot).ObjectBuffers; got != tc.want || got == 0 {
				t.Errorf("roles %v on the %q backend count %d bytes of object buffers, want %d", roles,
					tc.backend, got, tc.want)
			}
		}
	}
}

// A SET node.max_box_runs IS THE RUNS A NODE'S BOXES' LINE HOLDS; unset, the
// line's floor is one.
//
// Mutation: leave it out of the node.
func TestANodesBoxLineHoldsTheRunsItsConfigurationNames(t *testing.T) {
	t.Parallel()
	floor := func(set int) int64 {
		boot := &config.Bootstrap{}
		boot.Node.MaxBoxRuns = set
		n := Node(boot.Profile("node-a"), boot, 4)
		n.Runs = claudeDirect
		bytes, _ := n.BoxFloor()
		return bytes
	}
	if one, three := floor(0), floor(3); one == 0 || three != 3*one {
		t.Errorf("node.max_box_runs 3 keeps a boxes' line of %d bytes and unset %d, want three runs and one", three, one)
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
		if got := Node(boot.Profile("node-a"), boot, tc.cores).Conns; got != want {
			t.Errorf("roles %v on %d cores, store.max_open_conns %d: %d connections, want %d", tc.roles, tc.cores,
				tc.set, got, want)
		}
	}
}
