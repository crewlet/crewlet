package mailread

import (
	"errors"
	"strconv"
	"strings"
)

// maxWork is how much may be done to read the documents of a message: about what a second
// is, at a byte of a PDF in ten nanoseconds. Limits count work and never time, since what
// a check said of a message is kept by what was read of it: read again, it has to read the
// same.
const maxWork = 100_000_000

// workKept is the work that it costs to keep a small thing that a document says, such as a
// value of a PDF or a style of a letter, beside that of reading it. It is what most of them
// take in bytes, so a message has no more than 100 MB of them. A book of 350 pages has 5 MB.
const workKept = 100

// spend takes from the work that may still be done, and returns whether any is left. Each
// loop over what a stranger wrote asks it, and ends where there is none.
func (r *reader) spend(work int) bool {
	r.work -= work
	return r.work >= 0
}

// seek pays for looking for something by its name. One element can say a name of a megabyte, for
// which that takes 35 microseconds, and any number of others lead to it in a few bytes. Of a
// usual name it takes 20 nanoseconds, so the price is high, and no real file notices.
func (r *reader) seek(name string) bool { return r.spend(10 + len(name)/16) }

// document reads a file that is one. It returns what stands in it, or nil where that can't be
// read, and says in the words of the copy what became of it.
func (r *reader) document(f *File, data []byte) (s *sheet, end string) {
	if f.Kind != KindDocument && f.Kind != KindLockedDocument {
		return nil, "not read"
	}
	s = &sheet{r: r}
	show := map[string]func([]byte) (string, error){
		"application/pdf": s.showPDF, typeWord: s.showOffice, typeExcel: s.showOffice, typeSlides: s.showOffice,
	}[f.Shown]
	switch {
	case show == nil && f.Kind == KindLockedDocument: // which says why
		return nil, "not read"
	case show == nil:
		return nil, unreadForm.because()
	case s.isFull():
		return nil, unreadLong.because()
	}
	end, err := show(data)
	if err != nil {
		why, ok := errors.AsType[unread](err)
		switch {
		case !ok: // what the standard library has to say of a zip or of XML
			why = unreadBroken
		case why == unreadLocked: // which the file may say in a way that its bytes do not show
			f.Kind = KindLockedDocument
		}
		return nil, why.because()
	}
	f.Kind = KindDocument // also one that is encrypted, since it opens without a password
	r.room -= s.length
	return s, end
}

// isFull is whether no more of a document is read onto the sheet: the copy has no room for
// more of it, or nothing more may be done.
func (s *sheet) isFull() bool { return s.length+len(s.now) >= s.r.room || s.r.work < 0 }

// comment writes what somebody wrote beside a text.
func (s *sheet) comment(words string) {
	if words = s.r.name(words, maxAlt); words != "" {
		s.mark("comment: " + words)
	}
}

// whose says that all of the parts of a document stand below, of which it has count.
func whose(count int, part string) string {
	if count == 1 {
		return "whose 1 " + part + " stands below"
	}
	return "whose " + strconv.Itoa(count) + " " + part + "s stand below"
}

// unread is why the text of a document is not in the copy, as the copy says it.
type unread string

func (u unread) Error() string { return string(u) }

func (u unread) because() string { return "not read because " + string(u) }

const (
	unreadBroken   unread = "it is broken"
	unreadLocked   unread = "it opens only with a password"
	unreadLong     unread = "there is more in the message than is read"
	unreadPictures unread = "it has no text, only pictures"
	unreadEmpty    unread = "it has no text"
	unreadLetters  unread = "it does not say what its letters are"
	unreadForm     unread = "nothing here reads its format"
	unreadTwice    unread = "programs show different things of it"
)

// unreads are all the reasons.
var unreads = []unread{unreadBroken, unreadLocked, unreadLong, unreadPictures, unreadEmpty, unreadLetters, unreadForm, unreadTwice}

// allUnreads are they as the copy may have them, for a regular expression.
func allUnreads() string {
	var all []string
	for _, u := range unreads {
		all = append(all, string(u))
	}
	return strings.Join(all, "|")
}
