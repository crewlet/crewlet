package emaildomain_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// bucket is an object store in memory that a case can look into, and that counts what is read
// of it.
type bucket struct {
	*memobj.Backend
	t      testing.TB
	read   int64
	served int   // how many reads were for whoever downloads at a pace of their own
	fails  error // of the next reads
}

func (b *bucket) GetServed(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	b.served++
	return b.Get(ctx, name, off, n)
}

func (b *bucket) Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	from, err := b.Backend.Get(ctx, name, off, n)
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{counted{from, b}, from}, nil
}

// counted is a read of a bucket.
type counted struct {
	from io.Reader
	of   *bucket
}

func (c counted) Read(p []byte) (int, error) {
	if c.of.fails != nil {
		return 0, c.of.fails
	}
	n, err := c.from.Read(p)
	c.of.read += int64(n)
	return n, err
}

// bytes is what the bucket holds, by name.
func (b *bucket) bytes() map[string][]byte {
	b.t.Helper()
	held := map[string][]byte{}
	if err := b.List(b.t.Context(), func(o objstore.Info) error {
		ctx, cancel := objstore.WithBudget(b.t.Context(), objstore.ReadBudget(o.Size))
		defer cancel()
		from, err := b.Backend.Get(ctx, o.Name, 0, -1)
		if err != nil {
			return err
		}
		defer func() { _ = from.Close() }()
		held[o.Name], err = io.ReadAll(from)
		return err
	}); err != nil {
		b.t.Fatalf("look into the bucket: %v", err)
	}
	return held
}

// sealedFiles are the files of emails as they ship, in a bucket of the case's.
func sealedFiles(t testing.TB) (*emaildomain.SealedFiles, *bucket) {
	t.Helper()
	b := &bucket{Backend: memobj.New(), t: t}
	return b.server(), b
}

// server is what one server of the company has of b: its files, and nothing of its own.
func (b *bucket) server() *emaildomain.SealedFiles {
	b.t.Helper()
	objects, err := objstore.NewStore(b)
	if err != nil {
		b.t.Fatal(err)
	}
	keys := testKeys(b.t)
	files, err := emaildomain.NewSealedFiles(objects, func(context.Context) (*emaildomain.Keys, error) { return keys, nil })
	if err != nil {
		b.t.Fatalf("NewSealedFiles: %v", err)
	}
	return files
}

// theirs is an email that came in, and ours one that goes out, with something in every field.
func theirs(original string) emaildomain.File {
	return emaildomain.File{Body: email.Body{Text: "Dear Maya,\nmy card is 4111 1111 1111 1111."},
		Original: strings.NewReader(original), Size: int64(len(original))}
}

func ours() emaildomain.File {
	return emaildomain.File{Body: email.Body{Text: "Dear Jane, \x00\"no\" \xff", Unseen: "\u200b\U000e0068", Order: "Answer Jane Doe", Forwarded: "> Is it\nblue?",
		Proposed: "Shall I say no?", Bytes: []byte("To: <jane.doe@customer.example>\r\n"), Turn: "turn-7",
		Sources: []email.Source{{Tool: "read_page", Text: "Our prices: 12 €", Seen: true}, {Tool: "empty"}, {Tool: "agent", Text: "I read it"}}}}
}

func readAll(t testing.TB, from io.ReadCloser) (string, error) {
	t.Helper()
	defer func() { _ = from.Close() }()
	text, err := io.ReadAll(from)
	return string(text), err
}

// AN EMAIL'S FILE COMES BACK AS IT WAS, to the last sign, whatever anybody wrote into it. The
// agent has to read exactly what the check read, and an admin gets the email that arrived.
//
// Mutation: write the texts as JSON, or leave a source out of contents.
func TestAnEmailsFileComesBackAsItWas(t *testing.T) {
	t.Parallel()
	files, _ := sealedFiles(t)
	original := strings.Repeat("Received: from x\r\n\x00\xff", 20_000) // more than one chunk of a seal
	in, err := files.Keep(t.Context(), theirs(original))
	if err != nil {
		t.Fatalf("keep one that came in: %v", err)
	}
	if body, err := files.Body(t.Context(), in); err != nil || !reflect.DeepEqual(body, theirs("").Body) {
		t.Errorf("it says %+v, %v", body, err)
	}
	from, err := files.Original(t.Context(), in)
	if err != nil {
		t.Fatalf("Original: %v", err)
	}
	if got, err := readAll(t, from); err != nil || got != original {
		t.Errorf("of its original %d of %d bytes came back, %v", len(got), len(original), err)
	}

	out, err := files.Keep(t.Context(), ours())
	if err != nil {
		t.Fatalf("keep one that goes out: %v", err)
	}
	if body, err := files.Body(t.Context(), out); err != nil || !reflect.DeepEqual(body, ours().Body) {
		t.Errorf("ours says %+v, %v", body, err)
	}
	if _, err := files.Original(t.Context(), out); !errors.Is(err, email.ErrLost) {
		t.Errorf("one that did not come in has an original: %v", err)
	}
	none, err := files.Keep(t.Context(), emaildomain.File{})
	if err != nil {
		t.Fatalf("keep one that says nothing: %v", err)
	}
	if body, err := files.Body(t.Context(), none); err != nil || !reflect.DeepEqual(body, email.Body{}) {
		t.Errorf("one that says nothing says %+v, %v", body, err)
	}
}

// NOTHING OF AN EMAIL LIES IN THE STORE THAT CAN BE READ THERE: the bucket may be somebody
// else's. Two of the same are not the same there either.
//
// Mutation: hand the plain file to the store.
func TestNothingOfAnEmailsFileCanBeReadInTheStore(t *testing.T) {
	t.Parallel()
	files, b := sealedFiles(t)
	for _, f := range []emaildomain.File{theirs("Subject: Invoice 4711"), theirs("Subject: Invoice 4711"), ours()} {
		if _, err := files.Keep(t.Context(), f); err != nil {
			t.Fatal(err)
		}
	}
	held := slices.Collect(maps.Values(b.bytes()))
	if len(held) != 3 || bytes.Equal(held[0], held[1]) || bytes.Equal(held[1], held[2]) || bytes.Equal(held[0], held[2]) {
		t.Fatalf("%d files, some the same", len(held))
	}
	for _, sealed := range held {
		for _, word := range []string{"Maya", "4111", "Invoice", "Jane", "jane.doe", "read_page", "prices", "original", "text"} {
			if bytes.Contains(sealed, []byte(word)) {
				t.Errorf("the store holds %q", word)
			}
		}
	}
}

// WHAT IS READ OF A FILE IS WHOLE AND UNBROKEN, OR IT IS AN ERROR THAT NO SECOND TRY MENDS: one
// that is gone, cut short, changed or another email's. Its row may agree with what lies there,
// since whoever can write to the store may write to the rows too. And a store that breaks off
// has not said that anything is wrong.
//
// Mutation: seal to no object in sealedFor, take a cut original for its end in openFile.Read, or
// call every error an ErrUnreadable.
func TestABrokenFileIsNoEmail(t *testing.T) {
	t.Parallel()
	files, b := sealedFiles(t)
	original := strings.Repeat("0123456789abcdef", 10_000)
	one, err := files.Keep(t.Context(), theirs(original))
	if err != nil {
		t.Fatal(err)
	}
	two, err := files.Keep(t.Context(), theirs(strings.ToUpper(original)))
	if err != nil {
		t.Fatal(err)
	}
	stored := b.bytes()
	whole, other := stored[one.Key.Name()], stored[two.Key.Name()]
	last := bytes.Clone(whole)
	last[len(last)-20] ^= 1 // in the last chunk, far behind the text
	first := bytes.Clone(whole)
	first[100] ^= 1
	for name, c := range map[string]struct {
		lies     []byte
		textRead bool // the text before the damage is whole all the same
	}{
		"another email's":       {other, false},
		"changed at its start":  {first, false},
		"changed at its end":    {last, true},
		"cut in the original":   {whole[:len(whole)-1000], true},
		"cut between two parts": {whole[:len(whole)-len(whole)%(1<<16)], true},
		"cut in the text":       {whole[:100], false},
		"empty":                 {nil, false},
		"not sealed at all":     {[]byte(original), false},
	} {
		b.Corrupt(one.Key.Name(), c.lies)
		agrees := objstore.Object{Key: one.Key, Hash: objstore.HashOf(c.lies), Size: int64(len(c.lies))}
		for whose, o := range map[string]objstore.Object{"as its row has it": one, "with a row that agrees": agrees} {
			if body, err := files.Body(t.Context(), o); (err == nil) != c.textRead || err != nil && !errors.Is(err, emaildomain.ErrUnreadable) {
				t.Errorf("%s, %s: it says %q, %v", name, whose, body.Text, err)
			}
			from, err := files.Original(t.Context(), o)
			if err == nil {
				_, err = readAll(t, from)
			}
			if !errors.Is(err, emaildomain.ErrUnreadable) {
				t.Errorf("%s, %s: its original ends with %v", name, whose, err)
			}
		}
	}
	if err := b.Delete(t.Context(), two.Key.Name()); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Body(t.Context(), two); !errors.Is(err, emaildomain.ErrUnreadable) || !errors.Is(err, objstore.ErrNotFound) {
		t.Errorf("one that is gone: %v", err)
	}
	b.Corrupt(one.Key.Name(), whole)
	for name, breaks := range map[string]error{"breaks off": fmt.Errorf("the link broke: %w", io.ErrUnexpectedEOF),
		"does not answer": errors.New("nobody answers")} {
		b.fails = breaks
		if _, err := files.Body(t.Context(), one); err == nil || errors.Is(err, emaildomain.ErrUnreadable) {
			t.Errorf("a store that %s: %v, want that a second try may help", name, err)
		}
	}
}

// A FILE IS STORED WHOLE OR NOT AT ALL. The email is taken once its file is there, so one that
// breaks off on its way leaves nothing that a row could name.
//
// Mutation: end the seal where the original breaks off, in sealing.Read.
func TestAFileIsStoredWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	files, b := sealedFiles(t)
	broke := errors.New("the disk is gone")
	for name, original := range map[string]io.Reader{
		"it breaks off": io.MultiReader(strings.NewReader(strings.Repeat("x", 100_000)), failing{broke}),
		"at once":       failing{broke},
	} {
		f := theirs("")
		f.Original, f.Size = original, 200_000
		if o, err := files.Keep(t.Context(), f); !errors.Is(err, broke) {
			t.Errorf("%s: %+v, %v", name, o, err)
		}
	}
	longer := theirs(strings.Repeat("x", 1000))
	longer.Size = 10
	if _, err := files.Keep(t.Context(), longer); !errors.Is(err, objstore.ErrTooLarge) {
		t.Errorf("one that is longer than it says: %v", err)
	}
	left, leave := context.WithCancel(t.Context())
	leave()
	if _, err := files.Keep(left, theirs("x")); !errors.Is(err, context.Canceled) {
		t.Errorf("for a sender that left: %v", err)
	}
	if held := b.bytes(); len(held) != 0 {
		t.Errorf("the store holds %d files of them", len(held))
	}
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

// READING THE TEXT FETCHES NO ORIGINAL. An agent reads each email of a thread, and each may
// have 25 MB behind it.
//
// Mutation: read the file to its end in SealedFiles.Body.
func TestReadingTheTextFetchesNoOriginal(t *testing.T) {
	t.Parallel()
	files, b := sealedFiles(t)
	o, err := files.Keep(t.Context(), theirs(strings.Repeat("x", 5<<20)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := files.Body(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if b.read > 256<<10 { // four chunks of the seal
		t.Errorf("%d bytes were read for a text of 50", b.read)
	}
}

// A SLOW DOWNLOAD HOLDS UP NOBODY'S READING. Whoever takes an original does so at a pace of their
// own, for hours if they like, so it is read as every download is, which the engine's own reads do
// not wait for. A text that an agent reads is one of those.
//
// Mutation: open an original with Store.Open, or a text with Store.OpenServed.
func TestAnOriginalIsReadAsADownload(t *testing.T) {
	t.Parallel()
	files, b := sealedFiles(t)
	o, err := files.Keep(t.Context(), theirs("raw"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := files.Body(t.Context(), o); err != nil || b.served != 0 {
		t.Errorf("a text is read as %d downloads, %v", b.served, err)
	}
	from, err := files.Original(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := readAll(t, from); err != nil || raw != "raw" || b.served != 1 {
		t.Errorf("an original is read as %d downloads: %q, %v", b.served, raw, err)
	}
}

// AN EMAIL THAT WAS ACCEPTED OPENS ON EVERY SERVER, its text and its original, whatever became of
// the one that took it. Whoever wrote hears "accepted" once and never sends it again, so from
// that word on no server may be the only one that has it: not one that died right after, and not
// the rows of another that lack its record yet.
//
// Mutation: read the rows as they stand alone in Log.File, or seal with a key of the server's.
func TestAcceptedOpensOnEveryDataNode(t *testing.T) {
	t.Parallel()
	q, shared := broker(t), &bucket{Backend: memobj.New(), t: t}
	a, b := newNode(t, q, "a", shared.server(), atMonday), newNode(t, q, "b", shared.server(), atMonday)
	open := b.hold()
	b.barrier.Store(&open) // b's rows hear of the email once b asks for the whole log
	in := arrival(t, 1)
	original := "Subject: Subject\r\n\r\n" + strings.Repeat("Text 1\r\n", 40_000) // of several chunks
	in.Original, in.Size = strings.NewReader(original), int64(len(original))
	s, err := a.Take(t.Context(), in)
	if err != nil || s.State != email.StateAccepted {
		t.Fatalf("take an email: %+v, %v", s, err)
	}
	a.stop()

	if body, err := b.Body(t.Context(), s.ID); err != nil || body.Text != "Text 1" {
		t.Errorf("the other server's agent reads %q, %v", body.Text, err)
	}
	from, err := b.Original(t.Context(), s.ID)
	if err != nil {
		t.Fatalf("the original on the other server: %v", err)
	}
	if got, err := readAll(t, from); err != nil || got != original {
		t.Errorf("the original has %d bytes there, %v; want its %d", len(got), err, len(original))
	}
}
