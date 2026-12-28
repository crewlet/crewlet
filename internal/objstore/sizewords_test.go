package objstore_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/objstore"
)

// A LIMIT IS SAID IN THE UNIT A PERSON READS IT IN: whole GiB and MiB as such,
// and anything else in bytes rather than a rounded figure that is not the
// limit.
//
// Mutation: drop either arm and its row reads in bytes.
func TestASizeIsSaidInThePersonsUnit(t *testing.T) {
	t.Parallel()
	for n, want := range map[int64]string{
		1 << 30:       "1 GiB",
		100 << 20:     "100 MiB",
		1<<20 + 1:     "1048577 bytes",
		512:           "512 bytes",
		3 << 30:       "3 GiB",
		(1 << 30) / 2: "512 MiB",
	} {
		if got := objstore.SizeWords(n); got != want {
			t.Errorf("SizeWords(%d) = %q, want %q", n, got, want)
		}
	}
}

// A SIZE THAT NOBODY CHOSE IS SAID TO A TENTH, AND NO LARGER THAN IT IS, since what it says is what somebody asks for next.
//
// Mutations: round to the nearest tenth; leave the half byte out; say a whole number of MiB to a tenth, or one of bytes at all.
func TestASizeNobodyChoseIsSaidToATenth(t *testing.T) {
	t.Parallel()
	const twelveEight = 13743895347 // 12.8 GiB, as whole bytes.
	for n, want := range map[int64]string{
		twelveEight:           "12.8 GiB",
		twelveEight - 1:       "12.7 GiB",
		twelveEight + 100<<20: "12.8 GiB",
		1<<30 + 1:             "1.0 GiB",
		1<<30 - 1:             "1023.9 MiB",
		1<<40 + 1<<39 + 1:     "1.5 TiB",
		16 << 30:              "16 GiB",
		1536 << 20:            "1536 MiB",
		1<<20 - 1:             "1048575 bytes",
		0:                     "0 bytes",
	} {
		if got := objstore.SizeAbout(n); got != want {
			t.Errorf("SizeAbout(%d) = %q, want %q", n, got, want)
		}
	}
}
