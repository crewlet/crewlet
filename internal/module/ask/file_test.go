package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

const (
	posterID = "7f3a0c52-5d0e-4a6e-9a55-0c1d2e3f4a5b"
	digest   = "9f2c9f2c9f2c9f2c9f2c9f2c9f2c9f2c9f2c9f2c9f2c9f2c9f2c9f2c9f2c9f2c"
)

// newPoster is a bench whose program plans a poster of a picture, and of a sound and more
// pictures where the agent names them. Ada has every file in mine, of 20 MiB each, in this
// artifact and in another, and nothing may read them.
func newPoster(t *testing.T) *bench {
	t.Helper()
	b := newBench(t, "\nchecks:\n", "  poster:\n    about: Hang up a poster.\n    args:\n      says: {about: What it says}\n"+
		"      image: {about: Its picture, kind: file}\n      sound: {about: Its sound, kind: file, optional: true}\n"+
		"      shots: {about: More pictures, kind: files, optional: true}\n"+
		"    by: program\n    asks: {for: public}\n\nchecks:\n")
	b.finds = func(agent, named string) (*File, error) {
		artifact, at := posterID, path.Clean(named) // mine/./a.png is mine/a.png in other words.
		if rest, other := strings.CutPrefix(at, "other:"); other {
			artifact, at = "0b1c2d3e-5d0e-4a6e-9a55-0c1d2e3f4a5b", rest
		}
		if agent != "ada" || path.Dir(at) != "mine" {
			return nil, growth.Refuse(growth.RefusedNotFound, "there is no "+named+".")
		}
		return &File{Artifact: artifact, Path: at, Version: 3, File: call.File{Name: path.Base(at), Size: 20 << 20,
			Type: "image/png", SHA256: digest, Open: func(context.Context) (io.ReadCloser, error) {
				t.Errorf("%s is read before anybody allowed it", named)
				return nil, errors.ErrUnsupported
			}}}, nil
	}
	return b
}

// poster has the program say what it writes, after look, to ada's call with args besides
// the words.
func (b *bench) poster(t *testing.T, args map[string]any, look func(asktest.Question), writes ...string) (*Plan, error) {
	t.Helper()
	b.program["plan"] = func(_ context.Context, q asktest.Question) (any, error) {
		if look != nil {
			look(q)
		}
		return json.RawMessage(`{"class":"public","to":"hang it up","changes":[{"about":"The poster"}],"writes":[` + strings.Join(writes, ",") + `]}`), nil
	}
	tool, _ := b.Definition.Tool("poster")
	all := map[string]any{"says": "Hi", module.AskReason: "It is spring."}
	maps.Copy(all, args)
	return b.Plan(t.Context(), "ada", tool, all)
}

const hangs = `{"to":"hang it up","method":"POST","url":"` + api + `/v1/posters","as":"agent","body":["a",{"file":"args.image"},"b"]}`

// A PROGRAM HEARS WHAT A FILE IS, to judge it and to say so to its vendor: its name, its
// length, its type and its digest. Of several it hears each, in the agent's own order. Where
// the engine keeps one is nothing to a program.
//
// Mutation: hand it the reference, and it learns an artifact's id and no digest.
func TestAProgramHearsWhatAFileIs(t *testing.T) {
	b := newPoster(t)
	var asked asktest.Question
	args := map[string]any{"image": "mine/shot.png", "shots": []any{"mine/two.png", "mine/one.png"}}
	if _, err := b.poster(t, args, func(q asktest.Question) { asked = q }, hangs); err != nil {
		t.Fatal(err)
	}
	var said struct{ Args json.RawMessage }
	if err := json.Unmarshal(asked.Raw, &said); err != nil {
		t.Fatal(err)
	}
	file := func(name string) string {
		return `{"name":"` + name + `","size":20971520,"type":"image/png","sha256":"` + digest + `"}`
	}
	same(t, "a poster's arguments", said.Args, `{"says":"Hi","image":`+file("shot.png")+`,"shots":[`+file("two.png")+`,`+file("one.png")+`]}`)
	if strings.Contains(string(asked.Raw), posterID) || strings.Contains(string(asked.Raw), "mine/") {
		t.Errorf("the program hears where a file is kept: %s", asked.Raw)
	}
}

// A PLAN SENDS A FILE WHERE ITS REQUEST NAMES IT, and has those it sends in the order of the
// tool's arguments, and of a list. One that it leaves out is no part of what is allowed, and
// the limit of what somebody reads through is for words: a file has its own.
//
// Mutation: list every file that the agent named, and the card shows one that is not sent.
func TestAPlanSendsTheFilesItsRequestsName(t *testing.T) {
	b := newPoster(t)
	both := map[string]any{"image": "mine/shot.png", "sound": "mine/rain.ogg", "shots": []any{"mine/two.png", "mine/one.png", "mine/shot.png"}}
	sound := strings.Replace(hangs, `"b"]`, `{"file":"args.sound"},"b",{"file":"args.image"}]`, 1)
	shots := strings.Replace(hangs, `{"file":"args.image"},"b"]`, `{"file":"args.shots[2]"},"b",{"file":"args.shots[0]"}]`, 1)
	for name, c := range map[string]struct {
		writes []string
		files  []string
		placed []call.Placed
	}{
		"the picture alone": {[]string{hangs}, []string{"image shot.png"}, []call.Placed{{At: 1, File: call.File{Name: "shot.png"}}}},
		"both, one twice": {[]string{sound, hangs}, []string{"image shot.png", "sound rain.ogg"},
			[]call.Placed{{At: 1, File: call.File{Name: "shot.png"}}, {At: 1, File: call.File{Name: "rain.ogg"}}, {At: 2, File: call.File{Name: "shot.png"}}}},
		"the last of a list and its first": {[]string{shots}, []string{"shots[0] two.png", "shots[2] shot.png"},
			[]call.Placed{{At: 1, File: call.File{Name: "shot.png"}}, {At: 2, File: call.File{Name: "two.png"}}}},
		"none": {[]string{`{"method":"POST","url":"` + api + `/v1/posters","as":"agent","body":["ab"]}`}, nil, nil},
	} {
		p, err := b.poster(t, both, nil, c.writes...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var files []string
		for _, f := range p.Files {
			files = append(files, f.Place()+" "+f.Name)
			if f.Artifact != posterID || f.Version != 3 || f.Path != "mine/"+f.Name || f.SHA256 != digest {
				t.Errorf("%s: a file is %+v", name, f)
			}
		}
		if !slices.Equal(files, c.files) {
			t.Errorf("%s: it sends %q, want %q", name, files, c.files)
		}
		var placed []call.Placed
		for _, f := range p.Writes[0].Sends.Files {
			if f.Size != 20<<20 || f.SHA256 != digest || f.Open == nil {
				t.Errorf("%s: a request has %+v", name, f)
			}
			placed = append(placed, call.Placed{At: f.At, File: call.File{Name: f.Name}})
		}
		if !reflect.DeepEqual(placed, c.placed) || string(p.Writes[0].Sends.Body) != "ab" {
			t.Errorf("%s: its first request has %+v in %q, want %+v", name, placed, p.Writes[0].Sends.Body, c.placed)
		}
	}
	if b.requests() != "" {
		t.Errorf("the vendor got %s", b.requests())
	}
}

// A PROGRAM NEVER SENDS A FILE ITSELF, whatever it looks at: only what somebody has allowed
// does. A body names one by its argument, and only one that the call has.
//
// Mutation: let the run of a plan have the files its writes may send, and a program gives
// them to its vendor before anybody is asked.
func TestAFileLeavesWithAPlansWritesAlone(t *testing.T) {
	b := newPoster(t)
	mine := map[string]any{"image": "mine/shot.png"}
	if _, err := b.poster(t, mine, func(q asktest.Question) {
		for _, method := range []string{"GET", "POST"} {
			answer, err := q.Send(t.Context(), protocol.Request{Method: method, URL: api + "/v1/me", As: "agent", Body: []protocol.Piece{{File: "args.image"}}})
			if no, refused := errors.AsType[protocol.Refusal](err); !refused || !strings.Contains(string(no), "never by the program") {
				t.Errorf("a look by %s that sends a file has %+v, %v", method, answer, err)
			}
		}
	}, hangs); err != nil {
		t.Fatal(err)
	}
	mine["shots"] = []any{"mine/one.png", "mine/two.png"}
	for _, name := range []string{"args.sound", "args.says", "args.other", "image", "args.", "company.image",
		"args.shots", "args.shots[2]", "args.shots[-1]", "args.shots[00]", "args.shots[]", "args.shots.0", "shots[0]", "args.image[0]", "args.shots[0][0]"} {
		_, err := b.poster(t, mine, nil, strings.Replace(hangs, "args.image", name, 1))
		if why := failed(t, err).Why; !strings.Contains(why, `"`+name+`" is no file of this call: a body names one by its argument, such as args.image, `+
			`and one of a list by its place there, such as args.shots[0]`) {
			t.Errorf("a body with %s says %q", name, why)
		}
	}
	if b.requests() != "" {
		t.Errorf("the vendor got %s", b.requests())
	}
}

// A FILE THAT THE AGENT MAY NOT HAVE ENDS THE CALL before its program runs, in the words of
// whoever looked for it.
//
// Mutation: leave such a file out, and the program plans a call without it.
func TestAFileThatIsNotTheAgentsEndsTheCall(t *testing.T) {
	b := newPoster(t)
	for _, args := range []map[string]any{{"sound": "theirs/rain.ogg"}, {"shots": []any{"mine/one.png", "theirs/rain.ogg"}}} {
		args["image"] = "mine/shot.png"
		_, err := b.poster(t, args, func(asktest.Question) { t.Error("the program is asked") }, hangs)
		if no, ok := errors.AsType[*growth.Refusal](err); !ok || no.Kind != growth.RefusedNotFound || no.Said != "there is no theirs/rain.ogg." {
			t.Errorf("another agent's file says %v", err)
		}
	}
	o := b.Options
	o.Files = nil
	if _, err := New(o); err == nil || !strings.Contains(err.Error(), "takes a file, and nothing finds one") {
		t.Errorf("an asker that finds no files says %v", err)
	}
}

// A LIST HAS NO FILE TWICE, in whatever words it is named, so that a program never sends one
// for two. And a call has no more files than whoever allows it looks at, wherever it names
// them: past that nothing is looked for.
//
// Mutation: compare what the agent wrote, and one file in other words is two of a list.
func TestAListOfFilesIsHeldToItsRules(t *testing.T) {
	b := newPoster(t)
	many := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = fmt.Sprintf("mine/%d.png", i)
		}
		return out
	}
	looked, finds := 0, b.finds
	b.finds = func(agent, named string) (*File, error) { looked++; return finds(agent, named) }
	for name, c := range map[string]struct {
		args   map[string]any
		says   string // and nothing where it is planned
		looked int
	}{
		"one":                            {map[string]any{"shots": many(1)}, "", 2},
		"as many as a call has":          {map[string]any{"shots": many(module.MaxFiles - 1)}, "", module.MaxFiles},
		"one more":                       {map[string]any{"shots": many(module.MaxFiles)}, "a call takes 20 files at most, in all its arguments together.", 1},
		"one more with the sound":        {map[string]any{"sound": "mine/rain.ogg", "shots": many(module.MaxFiles - 1)}, "a call takes 20 files at most", 2},
		"the same again":                 {map[string]any{"shots": append(many(3), "mine/1.png")}, "shots has mine/1.png twice, and takes each file once.", 5},
		"the same in other words":        {map[string]any{"shots": append(many(3), "mine/./2.png")}, "shots has mine/./2.png twice, and takes each file once.", 5},
		"one that another argument has":  {map[string]any{"sound": "mine/shot.png", "shots": []any{"mine/shot.png"}}, "", 3},
		"the same path elsewhere":        {map[string]any{"shots": []any{"mine/1.png", "other:mine/1.png"}}, "", 3},
		"one that is no text, in a list": {map[string]any{"shots": []any{"mine/1.png", map[string]any{}}}, "there is no .", 3},
	} {
		looked, c.args["image"] = 0, "mine/shot.png"
		_, err := b.poster(t, c.args, nil, hangs)
		if no, refused := errors.AsType[*growth.Refusal](err); refused != (c.says != "") || err != nil && !refused || refused && !strings.HasPrefix(no.Said, c.says) {
			t.Errorf("%s: %v, want %q", name, err, c.says)
		}
		if looked != c.looked {
			t.Errorf("%s: %d files are looked for, want %d", name, looked, c.looked)
		}
	}
}
