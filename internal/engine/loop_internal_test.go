package engine

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// A LOOP WAITS EXACTLY WHAT ITS RUN ANSWERED, every time — the link between a
// duty's pace and when it next runs.
func TestALoopWaitsWhatItsRunAnswered(t *testing.T) {
	t.Parallel()
	answers := []time.Duration{time.Second, 15 * time.Second, 3 * time.Second, time.Second}
	next := 0 // touched only by the loop's goroutine
	waits := make(chan time.Duration)
	l := startLoop(t.Context(), func(ctx context.Context, d time.Duration) {
		select {
		case waits <- d:
		case <-ctx.Done():
		}
	}, func(context.Context) time.Duration {
		d := answers[next%len(answers)]
		next++
		return d
	})
	for i, want := range answers {
		if got := <-waits; got != want {
			t.Fatalf("wait %d = %v, want %v", i, got, want)
		}
	}
	l.stop()
}

// A WAKEFUL LOOP RUNS AS SOON AS IT IS WOKEN, by a call, also before it began, or by a change of the record that it watches, and otherwise when
// its run said. A call while it runs has it run once more. Once it is stopped it runs no more.
//
// Mutations: leave the watch out; wait the time out whatever happens; forget a call that comes while it runs; tell nobody else of a change; stop the
// watch alone, or the loop alone.
func TestAWakefulLoopRunsAsSoonAsItIsWoken(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var runs, told atomic.Int32
		changes := make(chan string)
		watch := func(ctx context.Context) (<-chan string, error) {
			out := make(chan string)
			go func() {
				defer close(out)
				for {
					select {
					case <-ctx.Done():
						return
					case change := <-changes:
						out <- change
					}
				}
			}()
			return out, nil
		}
		w := newWakeful()
		run := func(context.Context) time.Duration {
			if runs.Add(1) == 5 {
				w.wake()
			}
			return time.Hour
		}
		ran := func(when string, want, heard int32) {
			t.Helper()
			synctest.Wait()
			if runs.Load() != want || told.Load() != heard {
				t.Errorf("%s: it ran %d times and told of %d changes, want %d and %d", when, runs.Load(), told.Load(), want, heard)
			}
		}
		w.wake()
		startWakeful(t.Context(), w, "case", watch, func(change string) bool { return change == "all" }, run, func() { told.Add(1) })
		ran("as it starts, having been woken before", 2, 0)
		time.Sleep(time.Hour)
		ran("an hour later", 3, 0)
		changes <- "all"
		ran("with nothing changed", 3, 0)
		changes <- "one"
		ran("with a change", 4, 1)
		w.wake()
		ran("woken, and once more while it runs", 6, 1)
		w.stop()
		w.wake()
		time.Sleep(2 * time.Hour)
		ran("once it is stopped", 6, 1)
		select {
		case changes <- "another":
			t.Error("somebody still watches")
		default:
		}
	})
	var none *wakeful
	none.wake()
}
