package keylock

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// ONE AT A TIME HOLDS A KEY, and whoever holds another is in nobody's way.
//
// Mutation: hand a key out that is held, or have one lock for all of them.
func TestOneAtATimeHoldsAKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l Lock[string]
		began, holders, most := time.Now(), 0, 0
		for range 20 {
			go func() {
				release, err := l.Take(t.Context(), "a")
				if err != nil {
					t.Error(err)
					return
				}
				holders++
				most = max(most, holders)
				time.Sleep(time.Second)
				holders--
				release()
			}()
		}
		synctest.Wait()
		release, err := l.Take(t.Context(), "b")
		if err != nil || time.Since(began) != 0 {
			t.Errorf("another key is had after %v, %v", time.Since(began), err)
		}
		release()
		time.Sleep(time.Minute)
		synctest.Wait()
		if release, err = l.Take(t.Context(), "a"); err != nil || most != 1 || holders != 0 {
			t.Errorf("%d held the key at once, and %d hold it at the end, %v", most, holders, err)
		}
		release()
		if len(l.held) != 0 {
			t.Errorf("%d keys are kept that nobody holds", len(l.held))
		}
	})
}

// WHOEVER HAS LEFT WAITS NO LONGER, and takes the key from nobody. A key that they hold stays theirs until
// they give it back.
//
// Mutation: wait whatever the context is, leave the key taken, or free it as the context ends.
func TestWhoeverHasLeftWaitsNoLonger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l Lock[int]
		release, err := l.Take(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		ctx, leave := context.WithTimeout(t.Context(), time.Second)
		defer leave()
		began := time.Now()
		if _, err = l.Take(ctx, 1); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != time.Second {
			t.Errorf("whoever waits a second for it hears %v after %v", err, time.Since(began))
		}
		release()
		if release, err = l.Take(ctx, 1); err != nil {
			t.Errorf("a free key is refused with %v", err)
			return
		}
		synctest.Wait()
		if _, err = l.Take(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a key is handed out before whoever left gave it back: %v", err)
		}
		release()
	})
}
