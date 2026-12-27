package codehost_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
)

// slow is a host whose reads a case answers itself.
type slow struct {
	*fake
	read func(ctx context.Context, change codehost.Change) (codehost.Facts, error)
}

func (s slow) Read(ctx context.Context, _ string, change codehost.Change, _ codehost.Want) (codehost.Facts, error) {
	return s.read(ctx, change)
}

// changeAt is change n of acme/web at f.
func changeAt(f *fake, n int) codehost.Change {
	return f.ChangeOf(codehost.Repository{Host: f.Host(), Path: "acme/web"}, n)
}

// A PREVIEW IS READ ONCE A MINUTE, a failure as an answer, however its address spells the
// repository, and never from the wiring before this one.
//
// Mutation: keep what was read across a rewire, and a credential that was replaced goes on
// answering.
func TestAPreviewIsReadOnceAMinute(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := forge()
		f.facts = codehost.Facts{Title: "Add a ceiling"}
		h := hostsOf(f)
		look := func(when string, reads int, wantErr error) {
			t.Helper()
			for _, path := range []string{"acme/web", "Acme/Web"} {
				change := f.ChangeOf(codehost.Repository{Host: f.Host(), Path: path}, 41)
				if got, err := h.Preview(t.Context(), change); !errors.Is(err, wantErr) || got.Title != f.facts.Title {
					t.Errorf("%s: previewed %+v (%v)", when, got, err)
				}
			}
			if len(f.asked) != reads {
				t.Errorf("%s: the host was asked %d times, want %d", when, len(f.asked), reads)
			}
		}
		look("at first", 1, nil)
		time.Sleep(59 * time.Second)
		look("within the minute", 1, nil)
		f.err = codehost.ErrUnreached
		time.Sleep(time.Second)
		look("after it, where the host fails", 2, codehost.ErrUnreached)
		f.err = nil
		look("within the failure's minute", 2, codehost.ErrUnreached)
		h.Wire(f)
		look("wired again", 3, nil)
	})
}

// A READ THAT SAYS NOTHING OF THE CHANGE IS NOT KEPT: one that was out while the host was
// wired again, and one whose caller went away.
func TestAReadThatSaysNothingIsNotKept(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, reads, release := forge(), 0, make(chan struct{})
		h := &codehost.Hosts{}
		s := slow{f, func(ctx context.Context, _ codehost.Change) (codehost.Facts, error) {
			reads++
			select {
			case <-release:
				return codehost.Facts{Title: fmt.Sprint(reads)}, nil
			case <-ctx.Done():
				return codehost.Facts{}, ctx.Err()
			}
		}}
		h.Wire(s)
		old := make(chan string)
		go func() {
			got, _ := h.Preview(t.Context(), changeAt(f, 41))
			old <- got.Title
		}()
		synctest.Wait()
		h.Wire(s)
		close(release)
		if title := <-old; title != "1" {
			t.Errorf("whoever waited for the old wiring's answer got %q", title)
		}
		if got, err := h.Preview(t.Context(), changeAt(f, 41)); err != nil || got.Title != "2" {
			t.Errorf("after the rewire previewed %+v (%v), want a read of its own", got, err)
		}

		release = make(chan struct{})
		gone, leave := context.WithCancel(t.Context())
		left := make(chan error)
		go func() {
			_, err := h.Preview(gone, changeAt(f, 42))
			left <- err
		}()
		synctest.Wait()
		leave()
		if err := <-left; !errors.Is(err, context.Canceled) {
			t.Errorf("whoever went away got %v", err)
		}
		close(release)
		if got, err := h.Preview(t.Context(), changeAt(f, 42)); err != nil || got.Title != "4" {
			t.Errorf("the next one previewed %+v (%v), want a read of its own", got, err)
		}
	})
}

// FOUR PREVIEWS ARE READ AT ONCE and the others wait, no longer than their callers do, so
// a room of links is no burst against the account's limit.
//
// Mutation: begin each read as it is asked for, and five are out.
func TestFourPreviewsAreReadAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, begun, release := forge(), make(chan int, 6), make(chan struct{})
		h := &codehost.Hosts{}
		h.Wire(slow{f, func(_ context.Context, change codehost.Change) (codehost.Facts, error) {
			begun <- change.Number
			<-release
			return codehost.Facts{}, nil
		}})
		done := make(chan error, 5)
		for n := range 5 {
			go func() {
				_, err := h.Preview(t.Context(), changeAt(f, n+1))
				done <- err
			}()
		}
		synctest.Wait()
		if len(begun) != 4 {
			t.Errorf("%d reads are out, want 4", len(begun))
		}
		short, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		if _, err := h.Preview(short, changeAt(f, 6)); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("one that got no place in its caller's time answered %v", err)
		}
		close(release)
		for range 5 {
			if err := <-done; err != nil {
				t.Errorf("a preview answered %v", err)
			}
		}
		if len(begun) != 5 {
			t.Errorf("%d reads were made, want the five that had time", len(begun))
		}
	})
}

// 512 PREVIEWS ARE KEPT, and one more takes the place of the oldest.
func TestTheOldestPreviewMakesRoom(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := forge()
		h := hostsOf(f)
		for n := range 513 {
			if _, err := h.Preview(t.Context(), changeAt(f, n+1)); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)
		}
		f.asked = nil
		for _, n := range []int{2, 513, 1} {
			if _, err := h.Preview(t.Context(), changeAt(f, n)); err != nil {
				t.Fatal(err)
			}
		}
		if len(f.asked) != 1 || f.asked[0] != "reads acme/web!1" {
			t.Errorf("read again: %q, want the oldest alone", f.asked)
		}
	})
}
