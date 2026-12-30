package executorkeep

import (
	"strings"
	"testing"
)

// A KEPT TEXT NAMES NO BOX'S HOME BY ITS PATH, wherever a program or a person writes one, and leaves
// alone what only looks like it.
func TestAKeptTextNamesTheHomeOfItsBoxByNoPath(t *testing.T) {
	t.Parallel()
	const home = "/home/user"
	for text, want := range map[string]string{
		"/home/user":                   "${BOX_HOME}",
		"/home/user/":                  "${BOX_HOME}/",
		"node /home/user/.claude/x.js": "node ${BOX_HOME}/.claude/x.js",
		"PATH=/home/user/bin:/home/user/.local/bin":     "PATH=${BOX_HOME}/bin:${BOX_HOME}/.local/bin",
		`{"command":"set -e\n/home/user/x.sh"}`:         `{"command":"set -e\n${BOX_HOME}/x.sh"}`,
		`{"command":"\"/home/user/a b.sh\""}`:           `{"command":"\"${BOX_HOME}/a b.sh\""}`,
		"cc -I/home/user/include -L/home/user/lib":      "cc -I${BOX_HOME}/include -L${BOX_HOME}/lib",
		"file:///home/user/x and @/home/user/y":         "file://${BOX_HOME}/x and @${BOX_HOME}/y",
		"It lies in /home/user. It lay in /home/user.":  "It lies in ${BOX_HOME}. It lay in ${BOX_HOME}.",
		"在/home/user里":                                  "在${BOX_HOME}里",
		"#!/home/user/venv/bin/python\n":                "#!${BOX_HOME}/venv/bin/python\n",
		"$/home/user":                                   "$${BOX_HOME}",
		"/home/username /home/user2 /home/user-a":       "/home/username /home/user2 /home/user-a",
		"/home/user.bak /home/user_":                    "/home/user.bak /home/user_",
		"https://example.com/home/user/1":               "https://example.com/home/user/1",
		"src/home/user/a.go ./home/user ../home/user":   "src/home/user/a.go ./home/user ../home/user",
		"~/home/user **/home/user $(pwd)/home/user":     "~/home/user **/home/user $(pwd)/home/user",
		"${ROOT}/home/user a-b/home/user x-I/home/user": "${ROOT}/home/user a-b/home/user x-I/home/user",
		"$HOME ${HOME}/x ~/x /home /home/use":           "$HOME ${HOME}/x ~/x /home /home/use",
		"${BOX_HOME}/x ${BOX_HOME!} ${BOX_HOME":         "${BOX_HOME!}/x ${BOX_HOME!!} ${BOX_HOME",
		"${BOX_HOME/home/user}":                         "${BOX_HOME/home/user}",
	} {
		got := WithoutHome(text, home)
		if got != want {
			t.Errorf("%q is kept as %q, want %q", text, got, want)
		}
		if back := WithHome(got, home); back != text {
			t.Errorf("%q kept as %q is laid in the same home as %q", text, got, back)
		}
	}
}

// A HARNESS NAMES ITS DIRECTORY AS THE LINKS ON THE WAY RESOLVE, so a home has two paths, and one may hold
// the other: each is the home, and a text of either is laid by the next box's own.
func TestAHomeReachedThroughALinkIsNamedByEitherPath(t *testing.T) {
	t.Parallel()
	const linked, resolved = "/tmp/b/1/home", "/private/tmp/b/1/home"
	text := "cd " + linked + "/a && ls " + resolved + "/a " + linked + "-old " + resolved + "-old"
	want := "cd ${BOX_HOME}/a && ls ${BOX_HOME}/a " + linked + "-old " + resolved + "-old"
	for _, homes := range [][]string{{linked, resolved}, {resolved, linked}, {linked, "", resolved}} {
		if got := WithoutHome(text, homes...); got != want {
			t.Errorf("of a home at %q the text is kept as %q, want %q", homes, got, want)
		}
	}
	if got := WithHome("cat ${BOX_HOME}/a", "/tmp/b/2/home"); got != "cat /tmp/b/2/home/a" {
		t.Errorf("another box is given %q", got)
	}
	if got := WithoutHome("/a/b", ""); got != "/a/b" {
		t.Errorf("of no home the text is kept as %q", got)
	}
}

// WHAT A SEAT KEEPS SAYS THE SAME IN EVERY BOX: a text laid and taken again untouched is no change of the
// run's, and in its own box it is byte for byte what was written.
func FuzzAKeptTextIsTheSameInEveryBox(f *testing.F) {
	for _, text := range []string{"", "/", "$", "/b/1/home/x", "a/b/1/home", `\n/b/1/home/b/1/home`, "-I/b/1/home:/b/1/home.",
		"${BOX_HOME}${BOX_HOME!}${BOX_HOME", "${BOX_HOME/b/1/home}", "$/b/1/home${BOX_HOME!!!}/b/1/homely", "\xff/b/1/home\x00"} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		const here, there = "/b/1/home", "/another/2/home"
		kept := WithoutHome(text, here)
		if back := WithHome(kept, here); back != text {
			t.Fatalf("%q kept as %q is laid in its own box as %q", text, kept, back)
		}
		if strings.Contains(text, there) {
			return // a path of its own there
		}
		if again := WithoutHome(WithHome(kept, there), there); again != kept {
			t.Fatalf("%q kept as %q is kept as %q by another box that left it alone", text, kept, again)
		}
	})
}
