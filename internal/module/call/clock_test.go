package call

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// A CLOCK IS REFUSED WHERE THE VENDOR TAKES NOTHING THAT IS SIGNED BY IT WHILE THE TWO DIFFER.
// What is signed with a key alone says nothing of that, nor does a vendor that is down or an
// answer from a cache, and it is over once such a request is taken or the two agree. One that was
// taken with the clocks as far apart, within the hour, is refused for something else.
func TestAClockIsRefusedByWhatIsSignedWithIt(t *testing.T) {
	b := signing(t)
	if k := b.Clock(); k != (Clock{}) || k.Agrees() {
		t.Fatalf("before any answer the clock stands as %+v", k)
	}
	key := map[string]any{"key": "a"}
	var refused time.Time // when it began, zero while it is not
	for _, c := range []struct {
		name   string
		tool   string
		args   map[string]any
		status int
		ahead  time.Duration // this server's clock, before the vendor's
		header [2]string
		want   Clock // but for its times
		began  bool  // to be refused with this one
	}{
		{"a token that is refused, the clocks apart", "hours", nil, 401, 5 * time.Minute, [2]string{}, Clock{Ahead: 5 * time.Minute, Refused: true}, true},
		{"a whole request too", "object", key, 403, 6 * time.Minute, [2]string{}, Clock{Ahead: 6 * time.Minute, Refused: true}, false},
		{"a vendor that is down", "hours", nil, 502, 7 * time.Minute, [2]string{}, Clock{Ahead: 6 * time.Minute, Refused: true}, false},
		{"what a key signs is taken", "mine", nil, 200, 7 * time.Minute, [2]string{}, Clock{Ahead: 6 * time.Minute, Refused: true}, false},
		{"what a key signs is refused", "mine", nil, 401, 7 * time.Minute, [2]string{}, Clock{Ahead: 6 * time.Minute, Refused: true}, false},
		{"an answer from a cache", "mine", nil, 200, 0, [2]string{"Age", "12"}, Clock{Ahead: 6 * time.Minute, Refused: true}, false},
		{"an answer without a time", "hours", nil, 200, 0, [2]string{"Date", "today"}, Clock{Ahead: 6 * time.Minute, Refused: true}, false},
		{"a token that is taken all the same", "hours", nil, 200, 3 * time.Minute, [2]string{}, Clock{Ahead: 3 * time.Minute}, false},
		{"refused twenty minutes later", "hours", nil, 403, 4 * time.Minute, [2]string{}, Clock{Ahead: 3 * time.Minute}, false},
		{"once more, forty minutes later", "hours", nil, 401, 3 * time.Minute, [2]string{}, Clock{Ahead: 3 * time.Minute}, false},
		{"and an hour later", "hours", nil, 401, 3 * time.Minute, [2]string{}, Clock{Ahead: 3 * time.Minute, Refused: true}, true},
		{"it is taken again", "hours", nil, 200, 3 * time.Minute, [2]string{}, Clock{Ahead: 3 * time.Minute}, false},
		{"refused with the clock further off", "hours", nil, 401, 5 * time.Minute, [2]string{}, Clock{Ahead: 5 * time.Minute, Refused: true}, true},
		{"it is taken once more", "hours", nil, 200, 5 * time.Minute, [2]string{}, Clock{Ahead: 5 * time.Minute}, false},
		{"behind, and no yes either", "hours", nil, 400, -2 * time.Minute, [2]string{}, Clock{Ahead: -2 * time.Minute, Refused: true}, true},
		{"the clock is right, as any answer says", "mine", nil, 200, time.Minute, [2]string{}, Clock{Ahead: time.Minute}, false},
		{"a refusal for something else", "hours", nil, 401, -time.Minute, [2]string{}, Clock{Ahead: -time.Minute}, false},
	} {
		b.vendor.answer = func(w http.ResponseWriter, _ seen, _ int) {
			w.Header().Set("Date", b.clock.Now().Add(-c.ahead).Format(http.TimeFormat))
			if c.header[0] != "" {
				w.Header().Set(c.header[0], c.header[1])
			}
			w.WriteHeader(c.status)
			fmt.Fprint(w, `{}`)
		}
		_ = b.clock.Wait(t.Context(), 20*time.Minute)
		if c.began {
			refused = b.clock.Now()
		}
		if _, err := b.tool(t, c.tool, "ada", c.args); (err == nil) != (c.status == 200) {
			t.Fatalf("%s: it ends with %v", c.name, err)
		}
		got := b.Clock()
		if got.Ahead != c.want.Ahead || got.Refused != c.want.Refused || got.Refused && !got.Since.Equal(refused) || !got.Refused && !got.Since.IsZero() {
			t.Errorf("%s: the clock stands as %+v, want %+v since %s", c.name, got, c.want, refused)
		}
		if want := got.Ahead.Abs() <= time.Minute; got.Agrees() != want {
			t.Errorf("%s: that the two agree is %t", c.name, got.Agrees())
		}
	}
}

// WHAT A SERVER OF THE VENDOR'S OWN REFUSES COUNTS AS WELL: an agent may reach the app by that
// alone.
func TestAToolServerRefusesAClockToo(t *testing.T) {
	b := signing(t)
	b.vendor.answer = func(w http.ResponseWriter, _ seen, _ int) {
		w.Header().Set("Date", b.clock.Now().Add(-10*time.Minute).Format(http.TimeFormat))
		w.WriteHeader(http.StatusForbidden)
	}
	i := slices.IndexFunc(b.def.Agent.Servers, func(s module.Server) bool { return s.Name == "whole" })
	s, err := b.Server(t.Context(), &b.def.Agent.Servers[i], "ada")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := post(t, s); err != nil {
		t.Fatal(err)
	}
	if k := b.Clock(); !k.Refused || k.Ahead != 10*time.Minute {
		t.Errorf("the clock stands as %+v", k)
	}
}
