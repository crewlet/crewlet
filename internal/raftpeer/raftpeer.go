// Package raftpeer spells how nats-server's raft groups count a member: the metadata
// group its voters, and a stream's group the members that hold a copy.
//
// DERIVED FROM THE NAME, NOT LOOKED UP: a member learns another server's name only from that
// server (server/events.go, processNewServer). Once a stopped member's peers have restarted
// none can name it. They list it as "Server name unknown at this time", which held against its
// name reads as a member that is gone, and a removal by name finds no such server while every
// election goes on counting it. The peer id is in every such list.
//
// The membership suites of internal/queue/jetstream/jetstreamtest hold [IDOf] against running
// servers, so a nats-server upgrade that changed it fails there.
package raftpeer

import (
	"crypto/sha256"
	"strings"
)

// alphabet and length are how nats-server spells a raft peer id: the first eight bytes of a
// SHA-256, each mapped onto these 62 symbols (server/accounts.go digits and base,
// server/events.go getHash, and idLen in server/raft.go).
const (
	alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	length   = 8
)

// IDOf is the peer id that raft groups count the server of this name by, derived exactly as
// nats-server hashes a server's name into its raft node id.
func IDOf(name string) string {
	sum := sha256.Sum256([]byte(name))
	out := make([]byte, length)
	for i := range out {
		out[i] = alphabet[int(sum[i])%len(alphabet)]
	}
	return string(out)
}

// Valid is whether s is spelled as a peer id, the check an operator's gesture naming a voter is
// held to before the group is asked.
func Valid(s string) bool {
	if len(s) != length {
		return false
	}
	for i := range len(s) {
		if !strings.ContainsRune(alphabet, rune(s[i])) {
			return false
		}
	}
	return true
}
