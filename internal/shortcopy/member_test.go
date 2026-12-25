package shortcopy

import (
	"testing"

	"github.com/nats-io/nats-server/v2/server"
)

func ids(members ...string) (out []peerID) {
	for _, m := range members {
		out = append(out, idOf(m))
	}
	return out
}

// recordOf is the record of the member called self, which has heard the names of all others.
func recordOf(self string) *record {
	r := newRecord(self)
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		r.names[idOf(name)] = name
	}
	return r
}

// groupIs is a note of the group a, b and c, whose copies are as full as copies says.
func groupIs(copies map[string]fullness) roster {
	out := roster{}
	for _, name := range []string{"a", "b", "c"} {
		out[idOf(name)] = noted{Name: name, Copy: copies[name]}
	}
	return out
}

// peers is members as a server lists them that has heard their names.
func peers(members ...string) (out []*server.PeerInfo) {
	for _, m := range members {
		out = append(out, &server.PeerInfo{Name: m, Peer: string(idOf(m))})
	}
	return out
}

// A LOOK THAT CAN'T TELL LEAVES A COPY AS FULL AS IT WAS TAKEN FOR, and a mailbox that holds less
// is not said to have lost anything: an acknowledgement may be on its way.
func TestHowFullACopyIsGoesByTheLastLookThatCouldTell(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		is        verdict
		was, want fullness
	}{
		"not compared":                              {verdict{}, copyLacking, copyLacking},
		"open":                                      {verdict{compared: true, open: true}, copyLacking, copyLacking},
		"open, never seen":                          {verdict{compared: true, open: true}, copyUnseen, copyUnseen},
		"nothing missing":                           {verdict{compared: true}, copyLacking, copyWhole},
		"some missing":                              {verdict{compared: true, missing: 1}, copyWhole, copyLacking},
		"some of a mailbox's not":                   {verdict{compared: true, missing: 1, settles: true}, copyWhole, copyUnseen},
		"nothing missing, one maybe not written":    {verdict{compared: true, unsure: true}, copyLacking, copyLacking},
		"some missing, one maybe not written":       {verdict{compared: true, missing: 1, unsure: true}, copyWhole, copyLacking},
		"written again, not compared":               {verdict{}, copyStopped, copyUnseen},
		"written again, open":                       {verdict{compared: true, open: true}, copyStopped, copyUnseen},
		"written again, whole":                      {verdict{compared: true}, copyStopped, copyWhole},
		"written again, whole, maybe stopped again": {verdict{compared: true, unsure: true}, copyStopped, copyUnseen},
	} {
		if got := fullnessOf(c.is, c.was); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A COPY ITS SERVER NO LONGER WRITES IS NEITHER WHOLE NOR LACKING, whatever it holds and was taken
// for: it lacks what came since, and holds what the others may have dropped or lost. Nor does
// it make another one either.
//
// Mutation: leave it what it was taken for, or judge it by its counts.
func TestACopyThatStandsStillIsNeitherWholeNorLacking(t *testing.T) {
	t.Parallel()
	whole, short := held("b", 266, 1, 266), held("c", 197, 70, 266)
	for _, was := range []fullness{copyUnseen, copyWhole, copyLacking, copyStopped} {
		for name, c := range map[string]struct{ is, against streamCopy }{
			"as full": {whole, held("a", 266, 1, 266)}, "short": {short, whole}, "against one that stands still too": {whole, stopped(short)}, "against none": {whole, streamCopy{}},
		} {
			if got := stopped(c.is).fullness(c.against, was); got != copyStopped {
				t.Errorf("%s, taken for %q: %q, want it stopped", name, was, got)
			}
		}
		want := was
		if was == copyStopped {
			want = copyUnseen
		}
		if got := short.fullness(stopped(whole), was); got != want {
			t.Errorf("a short copy taken for %q, held against one that stands still: %q, want %q", was, got, want)
		}
	}
}

// A MEMBER'S STORE IS COPIED FIRST UNLESS SOMETHING RULES OUT THAT IT IS THE ONLY WHOLE ONE: it
// was seen to lack messages, or another whole one holds all that it does. One that stood still may
// be the last that holds what the others lost before that, and rules it out for nobody.
//
// Mutation: take one that stands still for lacking, or for whole.
func TestAStoreIsCopiedFirstUnlessItIsKnownNotToBeTheOnlyWholeOne(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		b, c   fullness
		behind string
		want   bool
	}{
		"never seen, another whole":   {copyUnseen, copyWhole, "", true},
		"never seen, another lacking": {copyUnseen, copyLacking, "", true},
		"whole, another unseen":       {copyWhole, copyUnseen, "", true},
		"whole, another lacking":      {copyWhole, copyLacking, "", true},
		"whole, as another is":        {copyWhole, copyWhole, "", false},
		"whole, and another was":      {copyWhole, copyWhole, "c", true},
		"lacking, another unseen":     {copyLacking, copyUnseen, "", false},
		"stopped, another whole":      {copyStopped, copyWhole, "", false},
		"stopped, and another was":    {copyStopped, copyWhole, "c", true},
		"stopped, another lacking":    {copyStopped, copyLacking, "", true},
		"stopped, as another is":      {copyStopped, copyStopped, "", true},
		"whole, another stopped":      {copyWhole, copyStopped, "", true},
		"never seen, another stopped": {copyUnseen, copyStopped, "", true},
	} {
		copies := map[peerID]fullness{idOf("b"): c.b, idOf("c"): c.c}
		if got := copyFirst(idOf("b"), copies, func(other peerID) bool { return other != idOf(c.behind) }); got != c.want {
			t.Errorf("%s: copied first %t, want %t", name, got, c.want)
		}
	}
}
