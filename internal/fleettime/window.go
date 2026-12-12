package fleettime

import "time"

// WindowClockErr is the most a node's measure of the fleet's time may err by
// and still correct a window's clock: every window ADR-0203 lists, from a
// person's credentials and sessions to a seat's grant and a turn's cap.
// Wider, it reads the node's own clock. Held so, two nodes end a deadline
// never early and at most 40 s late; a lapse (a step-up's, a grant's, a held
// call's), minted at the earliest and judged at the latest, never late and at
// most 40 s early, a grant off its credential seataccess.LapseLead before that
// (ADR-0203).
//
// One statelog.PositionHeartbeat: a healthy fleet's measure errs by about a
// second across regions (ADR-0201); past a beat the puts take seconds, as in
// an election, a stalled store or a round trip inflated on the network path.
const WindowClockErr = 10 * time.Second
