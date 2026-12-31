package statelog

import (
	"cmp"
	"errors"
)

// ErrFileReplaced is rows asked of another opening of the replicated file than the one a wait
// was about.
var ErrFileReplaced = errors.New("statelog: this node's replicated file was replaced while it was being read")

// Opened is the replicated estate as [OnOneFile] needs it: how often this node has opened the
// file ([store.ReplicatedReader.Opening]).
type Opened interface{ Opening() uint64 }

// OnOneFile runs ask, which waits for a position and then reads rows, and runs it once more
// where the file was replaced in between: the rows of a snapshot can end before the position
// the wait found reached. ask calls same inside its read transaction, before it reads, and
// answers its error; the second time that error stands ([ErrFileReplaced]).
//
// BY THE FILE, NOT THE POSITION: a loop may have passed the position again by the time anybody
// looks, over a transaction that still shows the rows from before. AND COUNTED BEFORE ASK TAKES
// ANY PLACE (a health's, [Runner.Reached], a wait's end): the other way round, a swap between
// the two leaves the last file's place beside the new one's count.
func OnOneFile(file Opened, ask func(same func() error) error) error {
	var err error
	for range 2 {
		opening := file.Opening()
		if err = ask(func() error {
			if file.Opening() != opening {
				return ErrFileReplaced
			}
			return nil
		}); !errors.Is(err, ErrFileReplaced) {
			return err
		}
	}
	return err
}

// wholeOnOneFile is [OnOneFile] for an ask of several transactions, judged once it is over. It
// may be asked again though it ended on one file, so it must change nothing.
func wholeOnOneFile(file Opened, ask func() error) error {
	return OnOneFile(file, func(same func() error) error {
		err := ask()
		return cmp.Or(same(), err)
	})
}
