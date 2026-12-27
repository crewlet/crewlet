package mailread

// maxWork is how much may be done to read the documents of a message: about what a second
// is, at a byte of a PDF in ten nanoseconds. Limits count work and never time, since what
// a check said of a message is kept by what was read of it: read again, it has to read the
// same.
const maxWork = 100_000_000

// unread is why the text of a document is not in the copy, as the copy says it.
type unread string

func (u unread) Error() string { return string(u) }

const (
	unreadBroken   unread = "it is broken"
	unreadLocked   unread = "it opens only with a password"
	unreadLong     unread = "there is more in it than is read"
	unreadPictures unread = "it has no text, only pictures"
	unreadLetters  unread = "it does not say what its letters are"
)
