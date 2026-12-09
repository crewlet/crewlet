package imagetest

import (
	"fmt"
	"time"
)

// AptFetchRetries is how many times apt fetches one file again before it
// fails it (Acquire::Retries), which a Dockerfile sets before its first fetch.
// apt waits 1 s before the first retry and doubles the wait, so a fetch rides
// out about 31 s of a mirror resetting or answering 5xx.
const AptFetchRetries = 5

// AptRetry is a shell fragment that begins a Dockerfile's RUN and defines
// crewlet_apt_retry, which runs its arguments: a step that fetches from apt's
// mirrors. While the step fails naming a mirror mid-sync ([aptRetryText]), it
// runs again from empty package lists after a wait, at most aptAttempts times;
// any other failure, or the last, ends the RUN at once with apt's own output.
//
// A MIRROR MID-SYNC IS RETRIED AS A STEP, NOT A FETCH: Acquire::Retries
// re-fetches a file that would not come, but an index served at the wrong size
// or hash is a fetch that came, so `apt-get update` drops it with a warning
// and exits 0, and the install fails on lists the mirror never finished
// (issue #849). Only a later update, once the mirror is whole, can read them.
var AptRetry = aptRetryText("/var/lib/apt/lists", aptAttempts, aptFirstWait)

// aptAttempts and aptFirstWait bound a step's retries: waits of 15, 30, 60
// and 120 s, about four minutes, which outlasts a mirror's rsync pass (the
// window in which its indexes and files disagree) and stays well inside
// buildTimeout, which the install itself shares.
const (
	aptAttempts  = 5
	aptFirstWait = 15 * time.Second
)

// aptRetryText is [AptRetry]'s fragment over lists (apt's lists directory),
// attempts and the first wait, which doubles; a case runs it on its own.
func aptRetryText(lists string, attempts int, firstWait time.Duration) string {
	return fmt.Sprintf(`crewlet_apt_retry() { n=1; w=%d; while :; do `+
		`out=$("$@" 2>&1); rc=$?; printf '%%s\n' "$out"; [ "$rc" -eq 0 ] && return 0; `+
		`case $out in *'Mirror sync in progress'*|*'Hash Sum mismatch'*|*'unexpected size'*) ;; *) return "$rc";; esac; `+
		`[ "$n" -ge %d ] && return "$rc"; `+
		`echo "crewlet_apt_retry: a mirror mid-sync (attempt $n of %d), again in ${w}s" >&2; `+
		`rm -rf '%s'/*; sleep "$w"; w=$((w * 2)); n=$((n + 1)); done; }; `,
		int(firstWait/time.Second), attempts, attempts, lists)
}
