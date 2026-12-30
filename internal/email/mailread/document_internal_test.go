package mailread

// ReadWith reads a message as Read does, with this much work for its documents. It returns how
// much was done.
func ReadWith(message []byte, work int) (Message, int) {
	r := newReader()
	r.work = work
	m := r.read(message)
	return m, work - r.work
}
