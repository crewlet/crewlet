package statelogtest

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/crewlet/crewlet/internal/statelog"
)

// BrokerAnswers is a log whose broker answers an append as a case has it.
type BrokerAnswers struct {
	statelog.Appender

	// Lose is that an append lands and its answer doesn't arrive, as where the connection
	// drops between the two.
	Lose atomic.Bool

	// Replicated is that an operation's second append is called a duplicate whatever it
	// expected of its subject, as the leader of a replicated stream does. A broker that runs
	// alone, as a test's does, checks the expectation first and refuses it.
	Replicated atomic.Bool

	before atomic.Pointer[func()]
	mu     sync.Mutex
	stored map[string]uint64
}

// Before has fn run once, before the next append reaches the log and after it was decided: where a
// case puts another try of the same write.
func (l *BrokerAnswers) Before(fn func()) { l.before.Store(&fn) }

// Append puts the record on the log and answers for it as the case has it.
func (l *BrokerAnswers) Append(ctx context.Context, subject, opID string, expect *uint64,
	payload []byte) (uint64, bool, error) {

	if fn := l.before.Swap(nil); fn != nil {
		(*fn)()
	}
	seq, duplicate, err := l.append(ctx, subject, opID, expect, payload)
	if err == nil && l.Lose.Load() {
		return 0, false, errors.New("nats: timeout")
	}
	return seq, duplicate, err
}

func (l *BrokerAnswers) append(ctx context.Context, subject, opID string, expect *uint64,
	payload []byte) (uint64, bool, error) {

	l.mu.Lock()
	defer l.mu.Unlock()
	if seq, held := l.stored[opID]; held && l.Replicated.Load() {
		return seq, true, nil
	}
	seq, duplicate, err := l.Appender.Append(ctx, subject, opID, expect, payload)
	if err == nil && !duplicate {
		if l.stored == nil {
			l.stored = map[string]uint64{}
		}
		l.stored[opID] = seq
	}
	return seq, duplicate, err
}
