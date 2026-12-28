package objstore

import "fmt"

// SizeWords is n bytes as a person reads a limit on stored bytes: in GiB or MiB
// where it is a whole number of them, in bytes otherwise — a project's file
// cap, an artifact's asset store.
//
// HERE, beside the store whose bytes every such limit counts, because two
// surfaces word one: a person told "104857601 bytes, and at most 104857600"
// reads two numbers they have to divide, and each surface kept its own copy
// of the conversion.
func SizeWords(n int64) string {
	switch {
	case n >= 1<<30 && n%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", n>>30)
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d bytes", n)
}

// SizeAbout is n bytes as a person reads a size that nobody chose to the byte: what [SizeWords] says of a whole number of MiB,
// and any other to a tenth, 12.8 GiB. ROUNDED DOWN, so that whoever asks for what it says asks for no more than n.
func SizeAbout(n int64) string {
	unit, name := int64(1<<20), "MiB"
	switch {
	case n < unit || n%unit == 0:
		return SizeWords(n)
	case n >= 1<<40:
		unit, name = 1<<40, "TiB"
	case n >= 1<<30:
		unit, name = 1<<30, "GiB"
	}
	// By half a byte more, which is what a tenth of a unit comes to once it is read back as whole bytes.
	return fmt.Sprintf("%d.%d %s", n/unit, (2*(n%unit)+1)*5/unit, name)
}
