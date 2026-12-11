package iam

import "time"

// WindowClockErr is the most a node's measure of the fleet's time may err by
// and still correct a window's clock: a credential's (a reset or first
// password link, a machine token), an invitation's, a session's ends, a
// step-up proof's, every end carried from them, and an agent seat's grant.
// Wider, it reads the node's own clock. Held so, two nodes end a window never
// early and at most 40 s late; a step-up and a grant, minted at the earliest
// and judged at the latest, never late and at most 40 s early, a grant off
// its credential seataccess.LapseLead before that (ADR-0203).
//
// One statelog.PositionHeartbeat: a healthy fleet's measure errs by about a
// second across regions (ADR-0201); past a beat the puts take seconds, as in
// an election, a stalled store or a round trip inflated on the network path.
const WindowClockErr = 10 * time.Second
