package costlimit

// Buckets is how many buckets l keeps, for the tests of when it forgets some.
func (l *Limiter) Buckets() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.principals) + len(l.scopes)
}
