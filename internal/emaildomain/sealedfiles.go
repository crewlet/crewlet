package emaildomain

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/secrets"
)

// SealedFiles are [Files] in the company's object store, where every node reaches them.
//
// SEALED ON ITS WAY INTO THE STORE, a chunk at a time, under the company's key for email: the
// bucket may be somebody else's, and nothing of an email is written to a disk in between. The
// seal is bound to the name of the object ([sealedFor]), so a file that is put in another
// one's place does not open.
//
// WHAT IS READ OF A FILE IS WHOLE AND UNBROKEN, or it is an error. Each chunk is authenticated
// in its place before a byte of it is handed out, so the text of an email can be read without
// the original behind it, of which there may be 25 MB.
type SealedFiles struct {
	objects *objstore.Store
	keys    KeySource
}

var _ Files = (*SealedFiles)(nil)

// NewSealedFiles builds them over the company's object store and its keys for email.
func NewSealedFiles(objects *objstore.Store, keys KeySource) (*SealedFiles, error) {
	if objects == nil || keys == nil {
		return nil, errors.New("emaildomain: the files of emails need the object store and the company's keys for email")
	}
	return &SealedFiles{objects: objects, keys: keys}, nil
}

// contents opens a file: it says how long each text is that stands behind it. They follow as
// they are, one directly behind the other and the original last, so a file takes the room that
// the book counts for it, whatever signs somebody writes.
//
// PART OF THE FORMAT, with the four bytes before it that say how long it is. Another one gets
// another number in [sealedFor], so that a server that doesn't know it opens nothing of it.
type contents struct {
	Text      int64          `json:"text,omitempty"`
	Unseen    int64          `json:"unseen,omitempty"`
	Order     int64          `json:"order,omitempty"`
	Forwarded int64          `json:"forwarded,omitempty"`
	Proposed  int64          `json:"proposed,omitempty"`
	Bytes     int64          `json:"bytes,omitempty"`
	Sources   []sourceLength `json:"sources,omitempty"`
	Original  int64          `json:"original,omitempty"`
	// Turn is no length but the id itself ([email.Body.Turn]).
	Turn string `json:"turn,omitempty"`
}

// sourceLength is one source of an email ([email.Source]) and how long its text is.
type sourceLength struct {
	Tool string `json:"tool,omitempty"`
	Seen bool   `json:"seen,omitempty"`
	Text int64  `json:"text,omitempty"`
}

// beforeOriginal is how many bytes stand between the contents and the original.
func (c contents) beforeOriginal() int64 {
	n := c.Text + c.Unseen + c.Order + c.Forwarded + c.Proposed + c.Bytes
	for _, s := range c.Sources {
		n += s.Text
	}
	return n
}

// sealedFor is what a file is sealed to: its format and the object that it is.
func sealedFor(key objstore.Key) []byte { return []byte("crewlet/email/file/v1/" + key.String()) }

// Keep stores f sealed, whole or not at all.
func (s *SealedFiles) Keep(ctx context.Context, f File) (objstore.Object, error) {
	keys, err := s.keys(ctx)
	if err != nil {
		return objstore.Object{}, fmt.Errorf("emaildomain: get the company's keys for email: %w", err)
	}
	c := contents{Text: int64(len(f.Body.Text)), Unseen: int64(len(f.Body.Unseen)), Order: int64(len(f.Body.Order)),
		Forwarded: int64(len(f.Body.Forwarded)), Proposed: int64(len(f.Body.Proposed)), Bytes: int64(len(f.Body.Bytes)), Turn: f.Body.Turn}
	parts := []io.Reader{strings.NewReader(f.Body.Text), strings.NewReader(f.Body.Unseen), strings.NewReader(f.Body.Order),
		strings.NewReader(f.Body.Forwarded), strings.NewReader(f.Body.Proposed), bytes.NewReader(f.Body.Bytes)}
	for _, source := range f.Body.Sources {
		c.Sources = append(c.Sources, sourceLength{Tool: source.Tool, Seen: source.Seen, Text: int64(len(source.Text))})
		parts = append(parts, strings.NewReader(source.Text))
	}
	if f.Original != nil {
		c.Original = f.Size
		parts = append(parts, f.Original)
	}
	says, err := json.Marshal(c)
	if err != nil {
		return objstore.Object{}, fmt.Errorf("emaildomain: encode what an email's file holds: %w", err)
	}
	says = append(binary.BigEndian.AppendUint32(nil, uint32(len(says))), says...)
	size := int64(len(says)) + c.beforeOriginal() + c.Original

	// MINTED FIRST, since the seal names it.
	key := s.objects.Mint()
	sealed := &sealing{plain: io.MultiReader(append([]io.Reader{bytes.NewReader(says)}, parts...)...)}
	if sealed.sealer, _, err = keys.files.Seal(&sealed.ready, sealedFor(key)); err != nil {
		return objstore.Object{}, fmt.Errorf("emaildomain: seal an email's file: %w", err)
	}
	o, err := s.objects.PutMinted(ctx, key, sealed, secrets.SealedStreamSize(size, contentKeyID),
		objstore.PutMeta{ContentType: "application/octet-stream"})
	if err != nil {
		return objstore.Object{}, fmt.Errorf("emaildomain: store an email's file: %w", err)
	}
	return o, nil
}

// sealing is plain sealed as it is read, so that a store's own pace is all there is.
type sealing struct {
	plain  io.Reader
	sealer io.WriteCloser // which writes into ready
	ready  bytes.Buffer
	over   bool
}

// Read is [io.Reader].
func (s *sealing) Read(p []byte) (int, error) {
	for s.ready.Len() == 0 {
		if s.over {
			return 0, io.EOF
		}
		_, err := io.CopyN(s.sealer, s.plain, secrets.StreamChunkBytes)
		if err == io.EOF { //nolint:errorlint // the end is io.EOF itself, as the store reads it
			// WITHOUT ITS LAST CHUNK NOBODY OPENS IT, so what breaks off is no file.
			s.over, err = true, s.sealer.Close()
		}
		if err != nil {
			return 0, err
		}
	}
	return s.ready.Read(p)
}

// Body reads what an email says, without its original.
func (s *SealedFiles) Body(ctx context.Context, o objstore.Object) (email.Body, error) {
	f, err := s.open(ctx, o, s.objects.Open)
	if err != nil {
		return email.Body{}, err
	}
	defer func() { _ = f.Close() }()
	body, err := f.body()
	if err != nil {
		return email.Body{}, unreadableFile(o, err)
	}
	return body, nil
}

// Original reads the email as it came in, at the pace of whoever downloads it, so it waits its
// turn among the node's downloads. What it hands out is only whole at its end. One that goes
// out has none, which is an [email.ErrLost]: its body has the finished email.
func (s *SealedFiles) Original(ctx context.Context, o objstore.Object) (io.ReadCloser, error) {
	f, err := s.open(ctx, o, s.objects.OpenServed)
	if err != nil {
		return nil, err
	}
	if f.holds.Original == 0 {
		_ = f.Close()
		return nil, fmt.Errorf("%w: this email did not come in, so there is no original of it", email.ErrLost)
	}
	if _, err = io.CopyN(io.Discard, f.plain, f.holds.beforeOriginal()); err != nil {
		_ = f.Close()
		return nil, unreadableFile(o, endedEarly(err))
	}
	return f, nil
}

// openFile is an email's file, opened behind its contents.
type openFile struct {
	object objstore.Object
	holds  contents
	plain  io.Reader
	stored io.Closer
}

// open opens the file that o is through read, and reads what it says it holds.
func (s *SealedFiles) open(ctx context.Context, o objstore.Object,
	read func(context.Context, objstore.Object) (io.ReadCloser, error)) (*openFile, error) {

	keys, err := s.keys(ctx)
	if err != nil {
		return nil, fmt.Errorf("emaildomain: get the company's keys for email: %w", err)
	}
	stored, err := read(ctx, o)
	if err != nil {
		return nil, unreadableFile(o, err)
	}
	f := &openFile{object: o, stored: stored}
	if f.plain, err = keys.files.Open(stored, sealedFor(o.Key)); err == nil {
		err = f.contents()
	}
	if err != nil {
		_ = stored.Close()
		return nil, unreadableFile(o, err)
	}
	return f, nil
}

// contents reads what the file says it holds, which is no more than there is of it.
func (f *openFile) contents() error {
	length, err := f.next(4)
	if err != nil {
		return err
	}
	says, err := f.next(int64(binary.BigEndian.Uint32(length)))
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(says))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&f.holds); err != nil {
		return errMisshapen // and not the decoder's error, which can quote what it read
	}
	return nil
}

// next reads the next n bytes of the file, all of them.
func (f *openFile) next(n int64) ([]byte, error) {
	if n < 0 || n > f.object.Size {
		return nil, errMisshapen
	}
	read := make([]byte, n)
	_, err := io.ReadFull(f.plain, read)
	return read, endedEarly(err)
}

// endedEarly is err, and [errMisshapen] where the file came to its end before what it says it
// holds. A store that broke off in the middle says so in words of its own.
func endedEarly(err error) error {
	if err == io.EOF || err == io.ErrUnexpectedEOF { //nolint:errorlint // the reader's own two words for it, bare
		return errMisshapen
	}
	return err
}

// body reads the texts that stand before the original.
func (f *openFile) body() (b email.Body, err error) {
	next := func(length int64) (text []byte) {
		if err == nil && length != 0 {
			text, err = f.next(length)
		}
		return text
	}
	b.Text, b.Unseen, b.Order = string(next(f.holds.Text)), string(next(f.holds.Unseen)), string(next(f.holds.Order))
	b.Forwarded, b.Proposed = string(next(f.holds.Forwarded)), string(next(f.holds.Proposed))
	b.Bytes, b.Turn = next(f.holds.Bytes), f.holds.Turn
	for _, source := range f.holds.Sources {
		b.Sources = append(b.Sources, email.Source{Tool: source.Tool, Seen: source.Seen, Text: string(next(source.Text))})
	}
	if err != nil {
		return email.Body{}, err
	}
	return b, nil
}

// Read is [io.Reader], of what stands behind that which was read before.
func (f *openFile) Read(p []byte) (int, error) {
	n, err := f.plain.Read(p)
	if err != nil && err != io.EOF { //nolint:errorlint // only the bare one is the end of a whole file
		err = unreadableFile(f.object, err)
	}
	return n, err
}

// Close ends the read.
func (f *openFile) Close() error { return f.stored.Close() }

// errMisshapen is a file that opens and is none of an email's.
var errMisshapen = errors.New("it does not hold what the file of an email does")

// unreadableFile is err as an [ErrUnreadable] where no second try helps: the file is gone, or
// it is not the one that was stored, or not of a shape that this version knows. A store that
// did not answer is none.
func unreadableFile(o objstore.Object, err error) error {
	for _, lasting := range []error{objstore.ErrNotFound, objstore.ErrCorrupt, secrets.ErrDecrypt, errMisshapen} {
		if errors.Is(err, lasting) {
			return fmt.Errorf("%w: the file %s of an email: %w", ErrUnreadable, o.Key, err)
		}
	}
	return fmt.Errorf("emaildomain: read the file %s of an email: %w", o.Key, err)
}
