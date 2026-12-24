package s3fake_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
)

// AN ANSWER SERVED IN PROCESS CROSSES AT THE BUCKET'S PACE, on the bubble's
// clock to the nanosecond the pace rounds to, AND LEAVES THE BUCKET'S HAND
// BEFORE ITS CLIENT READS IT, as loopback's socket buffers let it: the
// read-ahead cases count a range answered once the bucket has sent it.
//
// Mutation: give the body no buffer, and the unread answer stays in hand.
func TestAnAnswerServedInProcessCrossesAtThePaceAndLeavesTheBucketsHand(t *testing.T) {
	t.Parallel()
	srv := s3fake.Start(t, "files")
	const rate = 256 << 10
	srv.Latency = 100 * time.Millisecond
	srv.ConnBytesPerSecond = rate
	data := bytes.Repeat([]byte("in process "), rate/22)
	srv.Put("k", data)
	synctest.Test(t, func(t *testing.T) {
		c := srv.InProcess()
		get := func() *http.Response {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://bucket.invalid/files/k", nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			return res
		}

		began := time.Now()
		res := get()
		got, err := io.ReadAll(res.Body)
		took := time.Since(began)
		_ = res.Body.Close()
		if err != nil || !bytes.Equal(got, data) || res.ContentLength != int64(len(data)) {
			t.Fatalf("an answer served in process read %d of %d bytes (length %d), %v; want the object",
				len(got), len(data), res.ContentLength, err)
		}
		want := srv.Latency + time.Duration(float64(len(data))/rate*float64(time.Second))
		if took < want || took > want+time.Millisecond {
			t.Fatalf("an answer of %d bytes at %d a second crossed in %v; want %v, its latency and pace",
				len(data), rate, took, want)
		}

		unread := get()
		time.Sleep(time.Second)
		synctest.Wait()
		if n := srv.GetsInHand(); n != 0 {
			t.Fatalf("an answer the bucket had a second to send, unread by its client, left %d gets in "+
				"the bucket's hand; want none", n)
		}
		got, err = io.ReadAll(unread.Body)
		_ = unread.Body.Close()
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("the answer read after the bucket let it go read %d bytes, %v; want the object", len(got), err)
		}
	})
}

// A BODY READ TO ITS END STAYS AT ITS END, as net/http's does, whatever
// becomes of the request's context after it: the backend cancels its attempt
// as an answer ends, and the SDK reads an answer past its end (its 200-error
// check first, its deserializer after).
//
// Mutation: read the pieces again after the end, and a later read answers the
// cancellation instead.
func TestABodyReadToItsEndStaysAtItsEnd(t *testing.T) {
	t.Parallel()
	srv := s3fake.Start(t, "files")
	srv.Put("k", []byte("whole"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://bucket.invalid/files/k", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.InProcess().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if got, err := io.ReadAll(res.Body); err != nil || string(got) != "whole" {
		t.Fatalf("the body read %q, %v; want the object", got, err)
	}
	cancel()
	// Both of the read's waits are ready, and a select picks either: enough
	// reads that one going back to the pieces answers the cancellation.
	for range 64 {
		if n, err := res.Body.Read(make([]byte, 1)); n != 0 || err != io.EOF { //nolint:errorlint // a Reader answers io.EOF itself
			t.Fatalf("a read past the body's end, its request cancelled, answered %d bytes, %v; want io.EOF", n, err)
		}
	}
}
