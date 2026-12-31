package jsapi

import "time"

// ProvenFor is how long the end of a stream is gone by.
const ProvenFor = provenFor

// BetweenTries is the pause before a read asks again.
const BetweenTries = betweenTries

// MembersMost is how many questions go to the members for one read.
const MembersMost = membersMost

// Patient is l for a case that counts who was asked: a member's answer is waited for that long, however
// slow the box is.
func (l *Leader) Patient(wait time.Duration) *Leader {
	c := *l
	c.patience = wait
	return &c
}

// KnownForGood has what p knows now held against a leader for all of a case, however long the box
// takes for it.
func (p *Proof) KnownForGood() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = p.seen.Add(time.Hour)
}
