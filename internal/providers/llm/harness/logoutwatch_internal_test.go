package harness

import (
	"bytes"
	"strings"
	"testing"
)

// A MARKER IS FOUND IN THE LINE THE LOGOUT PRINTED, HOWEVER IT ARRIVED: split
// across writes, on a last line with no newline, or among a terminal's escape
// codes and carriage returns. Each would otherwise let a logout the vendor
// never confirmed read as done. What passes on to the operator is untouched.
//
// Mutations, each red: match each write rather than each line, or skip the
// unterminated last line.
func TestALogoutMarkerIsFoundInTheLineHoweverItArrived(t *testing.T) {
	t.Parallel()
	const marker = "The server sign-out could not be confirmed"
	for name, tc := range map[string]struct {
		writes []string
		want   string // the line the error quotes; "" for none
	}{
		"split across two writes": {
			writes: []string{"Logged out\nThe server sign-out could ", "not be confirmed, so it may stay active.\n"},
			want:   "The server sign-out could not be confirmed, so it may stay active.",
		},
		"on an unterminated last line": {
			writes: []string{"Logged out\n", "The server sign-out could not be confirmed"},
			want:   "The server sign-out could not be confirmed",
		},
		"inside a longer line with escape codes and a carriage return": {
			writes: []string{"\x1b[2K\r\x1b[33mwarning: The server \x1b[1msign-out\x1b[22m could not be confirmed, so it may stay active.\x1b[0m\r\n"},
			want:   "warning: The server sign-out could not be confirmed, so it may stay active.",
		},
		"a logout that was confirmed": {
			writes: []string{"Logged out\n"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var passed bytes.Buffer
			w := newLogoutWatch([]string{marker}, &passed)
			for _, s := range tc.writes {
				if n, err := w.Write([]byte(s)); err != nil || n != len(s) {
					t.Fatalf("Write = %d, %v; want %d, nil", n, err, len(s))
				}
			}
			err := w.unconfirmed()
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("a confirmed logout read as unconfirmed: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), `"`+tc.want+`"`)):
				t.Errorf("unconfirmed = %v, want it to quote %q", err, tc.want)
			}
			if got := strings.Join(tc.writes, ""); passed.String() != got {
				t.Errorf("the operator saw %q, want what the logout wrote, %q", passed.String(), got)
			}
		})
	}
}
