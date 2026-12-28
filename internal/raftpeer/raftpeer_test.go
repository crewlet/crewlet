package raftpeer

import "testing"

// A PEER ID IS SPELLED AS NATS-SERVER SPELLS ONE, and a name hashes to one. Whether the hash is
// nats-server's OWN is held in the cluster suite.
func TestAPeerIDIsSpelledAsTheServerSpellsOne(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"node-a", "crewlet-test-0", "", "a.b"} {
		if id := IDOf(name); !Valid(id) {
			t.Errorf("IDOf(%q) = %q, which is not spelled as a peer id", name, id)
		}
	}
	if IDOf("node-a") == IDOf("node-b") {
		t.Error("two names hash to one peer id")
	}
	for _, bad := range []string{"", "abc", "abcdefghi", "abcd-fgh", "abcdefg ", "node-a"} {
		if Valid(bad) {
			t.Errorf("%q reads as a peer id", bad)
		}
	}
}
