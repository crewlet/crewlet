package redact

import (
	"strings"
	"testing"
)

// writtenPieces are a piece stream's pieces, its markers counted.
type writtenPieces struct {
	strings.Builder
	markers int
}

func (w *writtenPieces) WritePiece(text []byte, _, _ int, marker bool) error {
	if marker {
		w.markers++
	}
	_, err := w.Write(text)
	return err
}

// tokensOut is text through a token stream, n bytes a write.
func tokensOut(t *testing.T, text string, n int) (string, int) {
	t.Helper()
	w := &writtenPieces{}
	s := NewTokenStream(w)
	for rest := text; rest != ""; {
		k := min(n, len(rest))
		if _, err := s.Write([]byte(rest[:k])); err != nil {
			t.Fatal(err)
		}
		rest = rest[k:]
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return w.String(), w.markers
}

// A TOKEN STREAM TAKES OUT WHAT THE RULES THAT NAME NO VALUE DO, and those
// alone, however its text is cut into writes: a password, an AWS secret and a
// private key's block stay, and a password's name reads nothing on.
//
// Mutation: keep one valued rule in the stream's table, drop a token's, or build
// it with the keys' stage, and the case goes red.
func TestATokenStreamTakesOutTheTokensAlone(t *testing.T) {
	t.Parallel()
	github := "ghp_" + strings.Repeat("aB3dE6gH9j", 4)
	anthropic := "sk-" + "ant-api03-" + strings.Repeat("Qw7eR2tY", 5)
	kept := []string{
		"password: Zz9Kq7Wm3Xv5Tn1R",
		"aws_secret_access_key = " + strings.Repeat("aB3d/F6h", 5),
		"-----BEGIN PRIVATE " + "KEY-----\n" + strings.Repeat("MIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n", 4) + "-----END PRIVATE " + "KEY-----",
		"now type your password:",
	}
	filler := strings.Repeat("a line of a record and more of it\n", 2*wholeBytes/34)
	text := strings.Join([]string{kept[0], github, kept[1], filler, kept[2], anthropic, kept[3]}, "\n") + "\x00" + github + "\x00"
	want := text
	for _, r := range tokenRules() {
		want = r.apply(want)
	}
	for _, n := range []int{len(text), 4096, 7} {
		got, markers := tokensOut(t, text, n)
		if got != want || markers != 3 {
			t.Errorf("in writes of %d, the stream put %d markers, want 3, and wrote what the rules do: %v", n, markers, got == want)
		}
		for _, k := range kept {
			if !strings.Contains(got, k) {
				t.Errorf("in writes of %d, %.40q is gone", n, k)
			}
		}
		if strings.Contains(got, github) || strings.Contains(got, anthropic) {
			t.Errorf("in writes of %d, a token is left", n)
		}
	}
	if tokens, all := len(tokenRules()), len(rules()); tokens == 0 || tokens >= all {
		t.Errorf("%d of the %d rules are tokens', want some and not all", tokens, all)
	}
}
