package emailapi

import "time"

// Counted is how many emails an erase counts at most.
const Counted = counted

// EraseFor has an erase end after d.
func (s *Service) EraseFor(d time.Duration) { s.eraseFor = d }
