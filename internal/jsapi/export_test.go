package jsapi

import "time"

// ProvenFor is how long a leader's word is gone by.
const ProvenFor = provenFor

// BetweenTries is the pause before a read asks again.
const BetweenTries = betweenPasses

// WroteForGood is [Proof.Wrote] of a write that is held against every read of a case, however long
// the box takes for it.
func (p *Proof) WroteForGood(subject string, sequence uint64) {
	p.Wrote(subject, sequence, time.Now())
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.wrote[subject]
	w.stored = w.stored.Add(time.Hour)
	p.wrote[subject] = w
}
