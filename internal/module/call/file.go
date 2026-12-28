package call

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"
)

// MaxFileBytes bounds the files of one request together. The engine holds them whole as it
// sends them: a signature over the body needs that, and so does another try. IT IS ALSO
// ALL THAT A NODE HOLDS OF FILES AT ONCE, whoever's requests they are in: agents that send
// many take no more of its memory than one does, and a large one goes alone.
const MaxFileBytes = 64 << 20

// filesRoom is what of it is free on this node. Whoever waits for some gets it in turn.
var filesRoom = semaphore.NewWeighted(MaxFileBytes)

// File is one that a request's body has. WHAT IT IS IS KNOWN BEFORE ANYBODY IS ASKED, by its
// digest, and its bytes are read only as the request leaves.
type File struct {
	Name string `json:"name" untrusted:"name"`
	Size int64  `json:"size"`
	Type string `json:"type"`

	// SHA256 is its digest in hexadecimal: what somebody allows is these bytes, wherever
	// they are kept by then.
	SHA256 string `json:"sha256"`

	Open func(context.Context) (io.ReadCloser, error) `json:"-"`
}

// Placed is a file in a body, behind At bytes of what stands there besides the files.
type Placed struct {
	At int `json:"at"`
	File
}

// Unread is a file that could not be read as its request was to leave, which it then did
// not.
type Unread struct {
	Name string `untrusted:"name"`
	Err  error
}

// Error is what failed, the store's own words with it.
func (u *Unread) Error() string { return u.Said() + ": " + u.Err.Error() }

// Said is what failed, for whoever asked for the request.
func (u *Unread) Said() string { return "the file " + u.Name + " could not be read" }

// Unwrap is why it could not.
func (u *Unread) Unwrap() error { return u.Err }

// drawn is r's body as somebody reads it, with what each file is where its bytes go.
func (r Passed) drawn() string {
	var b strings.Builder
	from := 0
	for _, f := range r.Files {
		fmt.Fprintf(&b, "%s(the file %s: %d bytes of %s, SHA-256 %s)", legible(r.Body[from:f.At]), f.Name, f.Size, f.Type, f.SHA256)
		from = f.At
	}
	b.WriteString(legible(r.Body[from:]))
	return b.String()
}

// whole is r's body with the bytes of its files, which are the ones of their digests or
// none. It waits for room for them, which done gives back.
func (r Passed) whole(ctx context.Context) (body []byte, done func(), err error) {
	var size int64
	for _, f := range r.Files {
		size += f.Size
	}
	if err = filesRoom.Acquire(ctx, size); err != nil {
		return nil, nil, &Unread{Name: r.Files[0].Name, Err: fmt.Errorf("this node was sending other files: %w", err)}
	}
	done = sync.OnceFunc(func() { filesRoom.Release(size) })
	body, from := make([]byte, 0, size+int64(len(r.Body))), 0
	for _, f := range r.Files {
		body, from = append(body, r.Body[from:f.At]...), f.At
		at := int64(len(body))
		body = body[:at+f.Size]
		if err = f.read(ctx, body[at:]); err != nil {
			done()
			return nil, nil, &Unread{Name: f.Name, Err: err}
		}
	}
	return append(body, r.Body[from:]...), done, nil
}

// read fills into with the whole of f.
func (f File) read(ctx context.Context, into []byte) error {
	from, err := f.Open(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	if _, err = io.ReadFull(from, into); err != nil {
		return err
	}
	if sum := sha256.Sum256(into); hex.EncodeToString(sum[:]) != f.SHA256 {
		return errors.New("what is kept there is not what it was")
	}
	return nil
}

// patient is client with a second more for each MiB of a body: a line of 8 Mbit/s sends it in
// that, and the largest body still leaves within the time that a call has once it is
// allowed (growth.ApplyBound), where it needn't wait for room.
func patient(client *http.Client, body int) *http.Client {
	more := time.Duration(body>>20) * time.Second
	if more == 0 || client.Timeout == 0 {
		return client
	}
	own := *client
	own.Timeout += more
	return &own
}
