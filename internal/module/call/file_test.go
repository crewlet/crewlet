package call

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// shelf is a store of files that a test fills, and counts what is read of it.
type shelf struct {
	bytes  map[string][]byte
	opened []string
}

// file keeps b under name, and is what a request has of it.
func (k *shelf) file(name, kind string, b []byte) File {
	if k.bytes == nil {
		k.bytes = map[string][]byte{}
	}
	k.bytes[name] = b
	return File{Name: name, Size: int64(len(b)), Type: kind, SHA256: string(objstore.HashOf(b)), Open: func(context.Context) (io.ReadCloser, error) {
		k.opened = append(k.opened, name)
		return io.NopCloser(bytes.NewReader(k.bytes[name])), nil
	}}
}

// A FILE IS SENT BYTE FOR BYTE IN ITS PLACE, wherever the body has it, and signed with the
// rest. Its request may change something, whatever the definition says of it: the vendor is
// given a file.
//
// Mutation: put a file behind what follows it, or take the definition's word that a search
// changes nothing.
func TestAFileIsSentInItsPlace(t *testing.T) {
	const form = "--b\r\nContent-Disposition: form-data; name=\"image\"\r\n\r\n"
	png, empty := []byte("\x89PNG\r\n\x00\xff"), []byte{}
	for name, c := range map[string]struct {
		body  string
		files []Placed
		want  string
	}{
		"in a form":  {form + "\r\n--b--\r\n", []Placed{{At: len(form)}}, form + string(png) + "\r\n--b--\r\n"},
		"on its own": {"", []Placed{{At: 0}}, string(png)},
		"twice":      {"a,b", []Placed{{At: 0}, {At: 2}}, string(png) + "a," + string(png) + "b"},
		"at the end": {"ab", []Placed{{At: 2}, {At: 2}}, "ab" + string(png) + string(png)},
		"an empty":   {"ab", []Placed{{At: 1, File: (&shelf{}).file("none.txt", "text/plain", empty)}}, "ab"},
	} {
		b, k := newBench(t), &shelf{}
		for i := range c.files {
			if c.files[i].Open == nil {
				c.files[i].File = k.file("shot.png", "image/png", png)
			}
		}
		if _, err := b.Make(t.Context(), Passed{Method: "POST", URL: tickets, As: "company", Body: []byte(c.body), Files: c.files}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := b.vendor.requests(); len(got) != 1 || got[0].body != c.want {
			t.Errorf("%s: the vendor got %+v, and should get %q", name, got, c.want)
		}
	}

	b, asked := signing(t), 0
	if _, err := b.pass(t, Passed{Method: "POST", URL: bucket + "/a/search", As: "bucket", Body: []byte("ab"),
		Files:   []Placed{{At: 1, File: (&shelf{}).file("shot.png", "image/png", png)}},
		Writing: func() error { asked++; return nil }}); err != nil {
		t.Fatal(err)
	}
	if got := b.last(t); got.body != "a"+string(png)+"b" || asked != 1 {
		t.Errorf("a search with a file in it is sent as %q, asked about %d times", got.body, asked)
	}
	checked(t, b.last(t), "a-signing-secret")
}

// ANOTHER TRY SENDS WHAT THE FIRST ONE DID, without a second look at where it is kept.
//
// Mutation: read the files for each try.
func TestAFileIsReadOnceForEveryTry(t *testing.T) {
	b, k := newBench(t), &shelf{}
	b.vendor.answer = func(w http.ResponseWriter, _ seen, n int) {
		if n < 3 {
			w.Header().Set("X-Left", "0")
			w.WriteHeader(http.StatusForbidden)
		}
	}
	files := []Placed{{At: 1, File: k.file("shot.png", "image/png", []byte("png"))}}
	if _, err := b.Make(t.Context(), Passed{Method: "POST", URL: tickets, As: "company", Body: []byte("ab"), Files: files}); err != nil {
		t.Fatal(err)
	}
	got := b.vendor.requests()
	if len(got) != 3 || slices.ContainsFunc(got, func(s seen) bool { return s.body != "apngb" }) || len(k.opened) != 1 {
		t.Errorf("a vendor that was busy twice got %+v, of a file read %d times", got, len(k.opened))
	}
}

// WHAT WAS ALLOWED IS THE FILE'S BYTES, so others are not sent, and neither is a part of
// them. Whoever asked is told which file it was, and not where or how the engine keeps it.
//
// Mutation: send what is read, whatever its digest.
func TestOtherBytesAreNotSentForAFile(t *testing.T) {
	broken := errors.New("dial objects.internal: refused")
	for name, change := range map[string]func(*shelf, *File){
		"others":         func(k *shelf, _ *File) { k.bytes["shot.png"] = []byte("gnp") },
		"fewer":          func(k *shelf, _ *File) { k.bytes["shot.png"] = []byte("pn") },
		"none":           func(k *shelf, _ *File) { k.bytes["shot.png"] = nil },
		"a broken store": func(_ *shelf, f *File) { f.Open = func(context.Context) (io.ReadCloser, error) { return nil, broken } },
	} {
		b, k := newBench(t), &shelf{}
		f := k.file("shot.png", "image/png", []byte("png"))
		change(k, &f)
		_, err := b.Make(t.Context(), Passed{Method: "POST", URL: tickets, As: "company", Files: []Placed{{File: f}}})
		no, unread := errors.AsType[*Unread](err)
		if !unread || no.Said() != "the file shot.png could not be read" || name == "a broken store" && !errors.Is(err, broken) {
			t.Errorf("%s: it says %v", name, err)
		}
		if got := b.vendor.requests(); len(got) != 0 {
			t.Errorf("%s: the vendor got %+v", name, got)
		}
	}
}

// A NODE HOLDS 64 MiB OF FILES AT ONCE, whoever's requests they are in. Those on their way
// have their room until the vendor has answered, or until one can't be read, and a request
// that gets none in its time is not sent.
//
// Mutation: read files without waiting for room, or keep it once they are sent.
func TestANodeHoldsSoMuchOfFilesAtOnce(t *testing.T) {
	b, k := newBench(t), &shelf{}
	f := k.file("shot.png", "image/png", []byte("png"))
	send := Passed{Method: "POST", URL: tickets, As: "company", Files: []Placed{{File: f}, {File: f}}}
	free := func(bytes int64) bool {
		there := filesRoom.TryAcquire(bytes)
		if there {
			filesRoom.Release(bytes)
		}
		return there
	}
	b.vendor.answer = func(http.ResponseWriter, seen, int) {
		if free(MaxFileBytes-5) || !free(MaxFileBytes-6) {
			t.Error("two files of 3 bytes are on their way, and the room they take is not 6 bytes")
		}
	}
	if _, err := b.Make(t.Context(), send); err != nil || !free(MaxFileBytes) {
		t.Errorf("they are sent (%v), and all the room is free again: %t", err, free(MaxFileBytes))
	}
	k.bytes["shot.png"] = []byte("gnp")
	if _, err := b.Make(t.Context(), send); err == nil || !free(MaxFileBytes) {
		t.Errorf("they can't be read (%v), and all the room is free again: %t", err, free(MaxFileBytes))
	}
	if k.opened = nil; !filesRoom.TryAcquire(MaxFileBytes) {
		t.Fatal("there is no room before anything is sent")
	}
	defer filesRoom.Release(MaxFileBytes)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := b.Make(ctx, send)
	no, unread := errors.AsType[*Unread](err)
	if !unread || no.Said() != "the file shot.png could not be read" || !errors.Is(err, context.Canceled) {
		t.Errorf("without room it says %v", err)
	}
	if len(k.opened) != 0 || len(b.vendor.requests()) != 1 {
		t.Errorf("without room, %q were read, and the vendor got %+v", k.opened, b.vendor.requests())
	}
}

// ALL OF A REQUEST IS HELD AT ONCE, so its files together have a limit, which is known
// before one is read. An auth that adds to a body would have to read what the files are in.
//
// Mutation: hold each file to the limit by itself, and a request has more than a node may hold.
func TestWhatNoRequestTakesOfFiles(t *testing.T) {
	k := &shelf{}
	half := k.file("half.bin", "application/octet-stream", []byte("a"))
	half.Size = MaxFileBytes / 2
	one := k.file("one.bin", "application/octet-stream", []byte("a"))
	for name, c := range map[string]struct {
		send Passed
		want string
	}{
		"64 MiB and a byte":  {Passed{Method: "POST", URL: tickets, As: "company", Files: []Placed{{File: half}, {File: half}, {File: one}}}, "files of more than 64 MiB together"},
		"a JSON body's auth": {Passed{Method: "POST", URL: tickets, As: "told", Body: []byte("{}"), Files: []Placed{{File: one}}}, "adds to a body, and to none with a file in it"},
		"a form's auth":      {Passed{Method: "POST", URL: tickets, As: "trade", Agent: "ada", Files: []Placed{{File: one}}}, "adds to a body, and to none with a file in it"},
	} {
		b := newBench(t)
		_, shown := b.Show(t.Context(), c.send)
		_, made := b.Make(t.Context(), c.send)
		for _, err := range []error{shown, made} {
			if no, ok := errors.AsType[*Unsent](err); !ok || !strings.Contains(no.Why, c.want) {
				t.Errorf("%s: it says %v, want %q", name, err, c.want)
			}
		}
		if len(b.vendor.requests()) != 0 {
			t.Errorf("%s reached the vendor", name)
		}
	}
	if len(k.opened) != 0 {
		t.Errorf("%q were read for nothing", k.opened)
	}
	b := newBench(t)
	if _, err := b.Show(t.Context(), Passed{Method: "POST", URL: tickets, As: "company", Files: []Placed{{File: half}, {File: half}}}); err != nil {
		t.Errorf("64 MiB are refused: %v", err)
	}
}

// A FILE IS SHOWN BY WHAT IT IS, without a byte of it read. What is shown differs where
// the file does, its place or its bytes, and from words that only say so.
//
// Mutation: leave the files out of what is drawn, and words pass for one.
func TestAFileIsShownByWhatItIs(t *testing.T) {
	b, k := newBench(t), &shelf{}
	png := k.file("shot.png", "image/png", []byte("png"))
	show := func(body string, files ...Placed) string {
		t.Helper()
		shown, err := b.Show(t.Context(), Passed{Method: "POST", URL: tickets, As: "company", Body: []byte(body), Files: files})
		if err != nil {
			t.Fatal(err)
		}
		all, err := json.Marshal(shown)
		if err != nil {
			t.Fatal(err)
		}
		return string(all)
	}
	one := show("ab", Placed{At: 1, File: png})
	words := "a(the file shot.png: 3 bytes of image/png, SHA-256 " + png.SHA256 + ")b"
	if !strings.Contains(one, `"Body":"`+words+`"`) {
		t.Errorf("it is shown as %s", one)
	}
	renamed, moved := png, k.file("shot.png", "image/png", []byte("gnp"))
	renamed.Type = "image/gif"
	seen := []string{one}
	for name, other := range map[string]string{
		"words like it": show(words),
		"another place": show("ab", Placed{At: 2, File: png}),
		"another type":  show("ab", Placed{At: 1, File: renamed}),
		"other bytes":   show("ab", Placed{At: 1, File: moved}),
		"it twice":      show("ab", Placed{At: 1, File: png}, Placed{At: 1, File: png}),
	} {
		if slices.Contains(seen, other) {
			t.Errorf("%s is shown as something else is: %s", name, other)
		}
		seen = append(seen, other)
	}
	if len(k.opened) != 0 || len(b.vendor.requests()) != 0 {
		t.Errorf("to show it, %q were read and %+v sent", k.opened, b.vendor.requests())
	}
}

// asked is what a request has when it leaves.
type asked func(*http.Request)

func (f asked) RoundTrip(r *http.Request) (*http.Response, error) {
	f(r)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
}

// A LARGE BODY HAS THE TIME IT NEEDS, and one without a file the time it always had.
//
// Mutation: give each the same, and 64 MiB never leave over a line of 8 Mbit/s.
func TestALargeBodyHasMoreTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var given time.Duration
		client := &http.Client{Timeout: Timeout, Transport: asked(func(r *http.Request) {
			until, _ := r.Context().Deadline()
			given = time.Until(until)
		})}
		for size, want := range map[int]time.Duration{0: Timeout, 1<<20 - 1: Timeout, 10 << 20: Timeout + 10*time.Second, MaxFileBytes: Timeout + 64*time.Second} {
			r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, tickets, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := patient(client, size).Do(r)
			if err != nil {
				t.Fatal(err)
			}
			if _ = resp.Body.Close(); given != want {
				t.Errorf("%d bytes have %s to leave, want %s", size, given, want)
			}
		}
		if client.Timeout != Timeout {
			t.Errorf("the client's own time is now %s", client.Timeout)
		}
	})
}
