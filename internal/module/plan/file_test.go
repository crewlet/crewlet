package plan_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/plan"
)

var (
	picture = call.File{Name: "phone.png", Size: 48123, Type: "image/png", SHA256: strings.Repeat("9f2c", 16)}
	digests = []string{"sha256:" + picture.SHA256}
)

// pictured is ops's release whose first request has a picture in it that ops named.
func pictured(t *testing.T, change func(*ask.Plan)) *plan.Plan {
	t.Helper()
	p := planned(t, func(p *ask.Plan) {
		p.Files = []ask.PlanFile{{Argument: "cover_image", File: ask.File{File: picture, Artifact: "7f3a", Path: "shots/phone.png", Version: 3}}}
		if change != nil {
			change(p)
		}
	})
	p.Sends[0].Body, p.Sends[0].Files = "a(the file phone.png)b", []call.Placed{{At: 1, File: picture}}
	return p
}

// A FILE IS ALLOWED BY ITS BYTES, for the place they are sent in. The same ones in a later
// version of their artifact are what was allowed, and words that only name a file are not.
//
// Mutation: have the digest of the requests without their files, and another picture goes
// out for the one that somebody looked at.
func TestAFileIsAllowedByItsBytes(t *testing.T) {
	t.Parallel()
	asked := pictured(t, nil)
	other := picture
	other.SHA256 = strings.Repeat("2c9f", 16)
	for name, change := range map[string]func(*plan.Plan){
		"other bytes":       func(p *plan.Plan) { p.Sends[0].Files[0].File = other },
		"another place":     func(p *plan.Plan) { p.Sends[0].Files[0].At = 2 },
		"another request":   func(p *plan.Plan) { p.Sends[0].Files, p.Sends[1].Files = nil, p.Sends[0].Files },
		"words of a file":   func(p *plan.Plan) { p.Sends[0].Files = nil },
		"the file and more": func(p *plan.Plan) { p.Sends[0].Files = append(p.Sends[0].Files, p.Sends[0].Files[0]) },
	} {
		p := pictured(t, nil)
		change(p)
		if p.Holds(asked.Binding()) || p.Subject() == asked.Subject() {
			t.Errorf("with %s it is still what was allowed", name)
		}
	}
	later := pictured(t, func(p *ask.Plan) { p.Files[0].Version, p.Files[0].Path = 4, "phones/one.png" })
	if !later.Holds(asked.Binding()) {
		t.Error("the same bytes in a later version are another call")
	}
}

// WHOEVER ANSWERS READS WHICH FILES GO OUT, beside the question in words, and on the card
// with where to look at each.
//
// Mutation: write its path as it stands, and an agent puts a link of its own beside the question.
func TestAnAdministratorReadsWhichFilesAreSent(t *testing.T) {
	t.Parallel()
	p := pictured(t, func(p *ask.Plan) { p.Files[0].Path = "shots/[phone](https://evil.example).png" })
	long := pictured(t, func(p *ask.Plan) { p.Files[0].Path = strings.Repeat("a/", 500) + "phone.png" })
	for _, got := range []string{p.Context(), long.Context()} {
		if !strings.Contains(got, "**Files it sends**\n\n- Cover image") || !strings.Contains(got, `48123 bytes of image\/png`) ||
			strings.Contains(got, "](") || strings.Contains(got, strings.Repeat(`a\/`, 200)) {
			t.Errorf("beside the question stands:\n%s", got)
		}
	}
	if got := planned(t, nil).Context(); strings.Contains(got, "Files it sends") {
		t.Errorf("a call without a file says:\n%s", got)
	}
	card := p.Card(false)
	if want := (growth.CardFile{Label: "Cover image", Type: "image/png", Size: 48123, SHA256: picture.SHA256, Artifact: "7f3a",
		Path: "shots/[phone](https://evil.example).png", Version: 3}); len(card.Files) != 1 || card.Files[0] != want {
		t.Errorf("the card has the files %+v, want %+v", card.Files, want)
	}
	if card.Sends[0].Body != "a(the file phone.png)b" {
		t.Errorf("the card shows %+v", card.Sends[0])
	}
}

// THE ACCESS LOG HAS A FILE BY ITS DIGEST, which is what went out, whatever it was called.
//
// Mutation: record its path, and the log keeps somebody's words in the clear.
func TestAFileIsRecordedByItsDigest(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*ask.Plan){
		"as it is":                nil,
		"beside a field so named": func(p *ask.Plan) { p.Changes[0].Fields[0].Name = "cover_image" },
		"named like a key":        func(p *ask.Plan) { p.Files[0].Name, p.Files[0].Path = key, key },
	} {
		r := pictured(t, change).Record()
		r.HeldCall, r.Turn = "h1", "run-1"
		kept := accessdomain.GrowthOf(growth.StepAsked, r)
		if err := kept.Validate(); err != nil {
			t.Fatalf("%s: the log refuses %+v: %v", name, r, err)
		}
		var files []string
		for _, c := range kept.Changes {
			if c.Label == "Cover image" && !c.Text {
				files = append(files, c.After)
			}
			if strings.Contains(c.After+c.Before+c.Label, key) || strings.Contains(c.After, "phone") {
				t.Errorf("%s: it has %+v", name, c)
			}
		}
		if !slices.Equal(files, digests) {
			t.Errorf("%s: it has the files %q, want %q", name, files, digests)
		}
	}
	unlogged := pictured(t, func(p *ask.Plan) { p.Files[0].Argument = "password" }).Record()
	unlogged.HeldCall, unlogged.Turn = "h1", "run-1"
	if err := accessdomain.GrowthOf(growth.StepAsked, unlogged).Validate(); err != nil {
		t.Errorf("a file under a name that the log doesn't take is refused: %v", err)
	}
}
