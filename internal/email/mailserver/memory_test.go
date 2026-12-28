package mailserver

import "testing"

// WHAT A SERVER MAY TAKE IS ITS LIMITS, and not what was measured: a machine keeps so much free for
// it, and where that is less than one email may take, an email that somebody makes on purpose ends
// another program there. These are the figures of the package doc.
//
// Mutations, each red: count what the heaviest known email takes; one email at work; no start; no
// proof that waits for the DNS; one delivery; no greeting; no trial.
func TestWhatAServerMayTakeIsItsLimits(t *testing.T) {
	const talks, atWork, waiting, deliveries, greetings, trial = 256 + 28, 2 * (512 + 28), 4*25 + 12*10, 8 * 40, 2 * 40, 2 * 40
	if got, want := Memory()>>20, int64(talks+atWork+waiting+deliveries+greetings+trial); got != want {
		t.Errorf("its processes may take %d MiB together, want %d", got, want)
	}
}
