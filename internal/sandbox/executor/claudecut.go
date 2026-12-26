package executor

import (
	"crypto/sha256"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// leftReading is what a take reads of a main thread that its count does not say
// ([sandbox.SessionLeft]), in the count's walk: the calls of Claude Code's own
// tools under way at its end, and its first name outside the form the resume's
// model reads ([threadLine.UnknownForm]).
//
// A CALL UNDER WAY IS ONE OF THE NEWEST REPLY'S WITH NO RESULT. The resume may
// leave it out ([whyUnanswered]), so the run that continues the session may see
// nothing of it, though the command may have run. The bridge logs the calls
// made over it, and tells each; no record of the engine's names these.
type leftReading struct {
	// reply is the digest of the newest reply's message id, and open its calls
	// with no result yet, by the digest of their ids.
	reply [sha256.Size]byte
	open  []openCall
	form  string
}

type openCall struct {
	id   [sha256.Size]byte
	name string
}

// openCallsMax bounds the calls of one reply held open: past it, a call is not
// named, and the words every cut-off session is told stand for it. A reply that
// makes 64 calls at once is past any a recorded thread holds.
const openCallsMax = 64

var _ threadReading = (*leftReading)(nil)

func (r *leftReading) line(l threadLine) {
	if r.form == "" {
		r.form = l.UnknownForm()
	}
	if !l.Head.Main() || l.Head.Type != recordUser && l.Head.Type != recordAssistant {
		return
	}
	m, err := l.Message()
	if err != nil {
		return
	}
	if l.Head.Type == recordUser {
		for _, call := range m.Calls() {
			id := sha256.Sum256([]byte(call.ID))
			r.open = slices.DeleteFunc(r.open, func(o openCall) bool { return o.id == id })
		}
		return
	}
	id, err := l.MessageID()
	if virtual, virtualErr := l.IsVirtual(); err != nil || virtual || virtualErr != nil {
		return
	}
	if reply := sha256.Sum256([]byte(id)); reply != r.reply || id == "" {
		r.reply, r.open = reply, r.open[:0]
	}
	for _, call := range m.Calls() {
		if strings.HasPrefix(call.Name, claudeBridgedToolPrefix) || !sandbox.OwnCallNamed(call.Name) ||
			len(r.open) == openCallsMax {
			continue
		}
		r.open = append(r.open, openCall{id: sha256.Sum256([]byte(call.ID)), name: call.Name})
	}
}

// refused and end say nothing here: the count beside this reading is unread
// where the thread was not read whole ([resumedReading]), and its caller then
// asks for no [leftReading.left].
func (r *leftReading) refused(*threadLineError) {}

func (r *leftReading) end(bool, error) {}

// left is what the walk read of a thread it read whole.
func (r *leftReading) left() sandbox.SessionLeft {
	left := sandbox.SessionLeft{Read: true, UnknownForm: r.form}
	for _, call := range r.open {
		if len(left.OwnCalls) < sandbox.OwnCallsMax && !slices.Contains(left.OwnCalls, call.name) {
			left.OwnCalls = append(left.OwnCalls, call.name)
		}
	}
	return left
}
