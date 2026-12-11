package iam

import "time"

// WindowClockErr is the most a node's measure of the fleet's time may err by
// and still correct an identity window's clock: a credential's (a reset or
// first password link, a machine token), an invitation's, a session's ends,
// and every end carried from them. Wider, the window reads the node's own
// clock. Held so, two nodes honour a window never early and at most four times
// this late, against two hours on the raw clock (ADR-0203).
//
// One statelog.PositionHeartbeat: a measure's error is two stamp-to-acks of a
// replicated put plus the store clock's drift over its 40 s history (ADR-0201),
// about a second for a healthy fleet across regions. Past a beat the puts take
// seconds, as in an election or a stalled store, or as a round trip inflated
// on the network path looks.
const WindowClockErr = 10 * time.Second
