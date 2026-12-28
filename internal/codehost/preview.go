package codehost

import (
	"context"
	"time"
)

// A LINK'S PREVIEW is a change read as any agent that can: a host has no grant for the
// person who looks at it, and only a change of the company's own is read, so a reader
// learns the title, the state and the size of what the link already points at.
//
// An answer is kept a while, a failure as long as any: everybody in a room previews the
// same links, against the one limit that the host has for the account.

// previewTTL is how long one is reused: a minute, the scale at which a change's state is
// worth drawing again.
const previewTTL = time.Minute

// previewEntries bounds what is kept: every link that a busy company shares in an hour,
// at well under a kibibyte each.
const previewEntries = 512

// previewReads bounds the previews this node reads at once: a room of links spends a
// handful of the account's requests rather than a burst, and a slow host holds four reads
// rather than every chat request. One that can't begin in its caller's time is a link
// drawn plain.
const previewReads = 4

// previewed is the change that a preview is of.
type previewed struct{ connection, ref string }

// preview is one that was read.
type preview struct {
	facts Facts
	err   error
	at    time.Time
}

// Preview is what change's link is drawn from: its facts without its reviews and files.
func (h *Hosts) Preview(ctx context.Context, change Change) (Facts, error) {
	s, err := h.of(change.Repository)
	if err != nil {
		return Facts{}, err
	}
	key := previewed{change.Host.Connection, change.Ref()}
	h.mu.Lock()
	wired := h.wired
	if hit, ok := h.previews[key]; ok && time.Since(hit.at) < previewTTL {
		h.mu.Unlock()
		return hit.facts, hit.err
	}
	h.mu.Unlock()
	h.once.Do(func() { h.reading = make(chan struct{}, previewReads) })
	select {
	case h.reading <- struct{}{}:
	case <-ctx.Done():
		return Facts{}, ctx.Err()
	}
	facts, err := s.Read(ctx, "", change, Want{})
	<-h.reading
	if err != nil && ctx.Err() != nil {
		// THE CALLER WENT AWAY, which says nothing about the change.
		return Facts{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.wired != wired {
		// WIRED AGAIN WHILE THIS WAS OUT: the old credential's answer is not kept.
		return facts, err
	}
	if h.previews == nil {
		h.previews = map[previewed]preview{}
	}
	if len(h.previews) >= previewEntries {
		h.dropOldest()
	}
	h.previews[key] = preview{facts: facts, err: err, at: time.Now()}
	return facts, err
}

// dropOldest drops the preview that was read longest ago.
func (h *Hosts) dropOldest() {
	var oldest previewed
	var at time.Time
	first := true
	for key, p := range h.previews {
		if first || p.at.Before(at) {
			oldest, at, first = key, p.at, false
		}
	}
	delete(h.previews, oldest)
}
