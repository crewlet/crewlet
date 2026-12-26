// Package brokerleavetest has members of internal/brokerleave ask each other within one process and on
// the caller's clock, a synctest bubble's among them, by the rule itself instead of a stand-in for it.
package brokerleavetest

import (
	"strconv"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/brokerleave"
)

// takes is what each question and each answer is on its way for, so that whoever asks in the same
// moment has begun before any question comes.
const takes = time.Millisecond

// Hub is what joins them. The zero value joins them all.
type Hub struct {
	// Reaches is whether what one member sends reaches another as it comes to it, nil for always.
	Reaches func(from, to string) bool

	mu        sync.Mutex
	answers   map[string]func([]byte) []byte
	addresses map[string]address
	opened    int
}

// address is where a member awaits answers.
type address struct {
	member string
	got    func([]byte)
}

// Wire is member's end of it.
func (h *Hub) Wire(member string) brokerleave.Wire { return wire{h, member} }

type wire struct {
	h      *Hub
	member string
}

func (h *Hub) reaches(from, to string) bool { return h.Reaches == nil || h.Reaches(from, to) }

// Answers implements [brokerleave.Wire].
func (w wire) Answers(say func([]byte) []byte) (func(), error) {
	w.h.mu.Lock()
	defer w.h.mu.Unlock()
	if w.h.answers == nil {
		w.h.answers = map[string]func([]byte) []byte{}
	}
	w.h.answers[w.member] = say
	return func() {
		w.h.mu.Lock()
		defer w.h.mu.Unlock()
		delete(w.h.answers, w.member)
	}, nil
}

// Opens implements [brokerleave.Wire].
func (w wire) Opens(got func([]byte)) (string, func(), error) {
	w.h.mu.Lock()
	defer w.h.mu.Unlock()
	if w.h.addresses == nil {
		w.h.addresses = map[string]address{}
	}
	w.h.opened++
	at := strconv.Itoa(w.h.opened)
	w.h.addresses[at] = address{w.member, got}
	return at, func() {
		w.h.mu.Lock()
		defer w.h.mu.Unlock()
		delete(w.h.addresses, at)
	}, nil
}

// Asks implements [brokerleave.Wire].
func (w wire) Asks(at string, question []byte) error {
	w.h.mu.Lock()
	defer w.h.mu.Unlock()
	for member := range w.h.answers {
		time.AfterFunc(takes, func() { w.h.asked(w.member, member, at, question) }) //fixedwait:simulated a question under way
	}
	return nil
}

// asked is from's question as it comes to member.
func (h *Hub) asked(from, member, at string, question []byte) {
	h.mu.Lock()
	say := h.answers[member]
	h.mu.Unlock()
	if say == nil || !h.reaches(from, member) {
		return
	}
	body := say(question)
	if body == nil {
		return
	}
	time.AfterFunc(takes, func() { //fixedwait:simulated an answer under way
		h.mu.Lock()
		to, open := h.addresses[at]
		h.mu.Unlock()
		if open && h.reaches(member, to.member) {
			to.got(body)
		}
	})
}
