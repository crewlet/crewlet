package yamledit_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/mergepatch"
	"github.com/crewlet/crewlet/internal/yamledit"
)

// What a change of a setting leaves of the text around it: everything.
func TestMergeChangesWhatThePatchNamesAndNoOtherByte(t *testing.T) {
	for _, tc := range []struct{ name, src, patch, want string }{
		{
			name: "a value, whose comment stays in its column",
			src: `
# This node.
node:
    id: node-1            # its name for good
    max_concurrent:   4   # runs at a time

    labels: {zone: a}
`,
			patch: `{"node":{"max_concurrent":16}}`,
			want: `
# This node.
node:
    id: node-1            # its name for good
    max_concurrent:   16  # runs at a time

    labels: {zone: a}
`,
		},
		{
			name:  "a value with a comment that stands in no column",
			src:   "\napi:\n  port: 8080  # the door\n  host: h\n",
			patch: `{"api":{"port":18080}}`,
			want:  "\napi:\n  port: 18080  # the door\n  host: h\n",
		},
		{
			name:  "a value too long for the column",
			src:   "\na: x  # one\nbb: y # two\n",
			patch: `{"a":"a value of many words"}`,
			want:  "\na: a value of many words  # one\nbb: y # two\n",
		},
		{
			name:  "strings, in the quotes they had",
			src:   "\na: \"x\"\nb: 'y'\nc: z\nd: w\n",
			patch: `{"a":"it's","b":"it's","c":"8","d":"two\nlines"}`,
			want:  "\na: \"it's\"\nb: 'it''s'\nc: \"8\"\nd: \"two\\nlines\"\n",
		},
		{
			name:  "values that follow wide letters",
			src:   "\n\"größe\": [é, 日本] # ü\nnext: {ключ: a, b: c}\n",
			patch: `{"größe":["é","本"],"next":{"b":"d"}}`,
			want:  "\n\"größe\": [é, 本] # ü\nnext: {ключ: a, b: d}\n",
		},
		{
			name: "a value nobody had written",
			src: `
stream:           # the log
  type:           # which one
  sync:
`,
			patch: `{"stream":{"type":"embedded","sync":"30s"}}`,
			want: `
stream:           # the log
  type: embedded  # which one
  sync: 30s
`,
		},
		{
			name: "a value on the line under its key",
			src: `
issuer:   # who signs
  # the public one
  https://id.example.com
next: 1
`,
			patch: `{"issuer":"https://sso.example.com"}`,
			want: `
issuer:   # who signs
  # the public one
  https://sso.example.com
next: 1
`,
		},
		{
			name:  "values whose comments touch them",
			src:   "\na: \"x\"#one\nb:\n  [1]#two\nc: 1\n",
			patch: `{"a":"y","b":{"d":2}}`,
			want:  "\na: \"y\"#one\nb:\n  #two\n  d: 2\nc: 1\n",
		},
		{
			name:  "words folded over two lines, and a text on lines of its own",
			src:   "\na: one\n  two   # beside\nb: |  # header\n  text\n\n  more\n\nc: >-\n  folded\n  text\nd: 1\n",
			patch: `{"a":1,"b":"short","c":null}`,
			want:  "\na: 1   # beside\nb: short\n\nd: 1\n",
		},
		{
			name: "a new entry, under what was said last of the others",
			src: `
node:
  id: a
  # roles: [data]

  # Another thought.
api:
  port: 1
`,
			patch: `{"node":{"labels":{"zone":"b","disk":"ssd"}}}`,
			want: `
node:
  id: a
  # roles: [data]
  labels:
    disk: ssd
    zone: b

  # Another thought.
api:
  port: 1
`,
		},
		{
			name:  "new entries, set in as far as the document sets its own",
			src:   "\nnode:\n    id: a\napi: {}\n",
			patch: `{"node":{"boxes":{"max_cores":2}},"api":{"public":{"port":1}}}`,
			want:  "\nnode:\n    id: a\n    boxes:\n        max_cores: 2\napi:\n    public:\n        port: 1\n",
		},
		{
			name:  "a new entry of the document, set apart as the others are",
			src:   "\na:\n  b: 1\n\nc: 2\n# The end.\n",
			patch: `{"e":[1],"d":{"x":true}}`,
			want:  "\na:\n  b: 1\n\nc: 2\n# The end.\n\nd:\n  x: true\n\ne:\n  - 1\n",
		},
		{
			name:  "a new entry of a document that sets none apart",
			src:   "\na: 1\nb: 2",
			patch: `{"c":3}`,
			want:  "\na: 1\nb: 2\nc: 3",
		},
		{
			name: "an entry that goes, with the comment beside it",
			src: `
stream:
  type: embedded
  # Where it keeps its files.
  store_dir: "./data/stream"  # required on a member
                            #   and nowhere else
  # How many copies.
  replicas: 1
`,
			patch: `{"stream":{"store_dir":null}}`,
			want: `
stream:
  type: embedded
  # Where it keeps its files.
  # How many copies.
  replicas: 1
`,
		},
		{
			name:  "a block that goes, with all that is inside",
			src:   "\na: 1\nb:   # beside\n  # inside\n  c:\n    - d # deep\n  # after\n# under\ne: 2\n",
			patch: `{"b":null}`,
			want:  "\na: 1\n# under\ne: 2\n",
		},
		{
			name:  "the last of a block's entries",
			src:   "\nlabels:   # of this node\n  # where it stands\n  zone: a   # the first\nnext:     # two\n  - 1\n",
			patch: `{"labels":{"zone":null},"next":[]}`,
			want:  "\nlabels: {}   # of this node\n  # where it stands\nnext: []     # two\n",
		},
		{
			name:  "a value that becomes a block, and a block that becomes a value",
			src:   "\na: 1    # one\nb:      # two\n  c: 1\n  # inside\n  d: 2\ne: {}\nf:\n  - 1\n",
			patch: `{"a":{"x":[1,{"w":2}]},"b":"new","e":{"z":0},"f":{"g":1}}`,
			want:  "\na:      # one\n  x:\n    - 1\n    - w: 2\nb: new  # two\ne:\n  z: 0\nf:\n  g: 1\n",
		},
		{
			name: "a list, of which only the items that move are touched",
			src: `
peers:
  # the first
  - "nats://one:6222"    # rack 1
  # the second
  - "nats://two:6222"    # rack 2
                         #   the noisy one
  - "nats://three:6222"
  # - "nats://four:6222"
next: 1
`,
			patch: `{"peers":["nats://zero:6222","nats://one:6222","nats://2:6222","nats://three:6222","nats://five:6222"]}`,
			want: `
peers:
  - "nats://zero:6222"
  # the first
  - "nats://one:6222"    # rack 1
  # the second
  - "nats://2:6222"
  - "nats://three:6222"
  # - "nats://four:6222"
  - "nats://five:6222"
next: 1
`,
		},
		{
			name:  "a list set in no further than its key, of items with entries",
			src:   "\nkeys:\n- id: a\n  material: ${A}\n-\n  # the old one\n  id: b\n  material: ${B}\n- id: c\n",
			patch: `{"keys":[{"id":"a","material":"${A}"},{"id":"c"},{"id":"d","material":"${D}"}]}`,
			want:  "\nkeys:\n- id: a\n  material: ${A}\n- id: c\n- id: d\n  material: ${D}\n",
		},
		{
			name:  "lists in brackets",
			src:   "\na: [x, y, z]\nb: [x, y, z, ]\nc: [ x ]  # c\nd: [x, y]\ne: []\nf: [x, y]\n",
			patch: `{"a":["y","new, one"],"b":["w","x","z","v"],"c":[],"d":["p","q","r"],"e":["x"],"f":["x","m","y"]}`,
			want:  "\na: [y, 'new, one']\nb: [w, x, z, v, ]\nc: []  # c\nd: [p, q, r]\ne:\n  - x\nf: [x, m, y]\n",
		},
		{
			name:  "a list in brackets with a line for each item",
			src:   "\nroles: [\n  ingress,\n  data,\n  workers\n]\nnext: 1\n",
			patch: `{"roles":["ingress","workers","more"]}`,
			want:  "\nroles: [\n  ingress,\n  workers,\n  more\n]\nnext: 1\n",
		},
		{
			name:  "mappings in brackets",
			src:   "\na: {b: 1, c: {d: 2}, e: [f]}\ng: {h: 1}\n",
			patch: `{"a":{"b":null,"c":{"d":3,"x":{"w":[1]}},"e":["f","g"]},"g":{"h":null}}`,
			want:  "\na: {c: {d: 3, x: {w: [1]}}, e: [f, g]}\ng: {}\n",
		},
		{
			name:  "a document in JSON, which it stays",
			src:   "{\n  \"node\": {\"id\": \"a\", \"labels\": null},\n  \"api\": {\n    \"port\": 1\n  }\n}\n",
			patch: `{"node":{"id":"<b>","labels":{"zone":"c"}},"api":{"host":"h"}}`,
			want: "{\n  \"node\": {\"id\": \"<b>\", \"labels\": {\"zone\":\"c\"}},\n" +
				"  \"api\": {\n    \"port\": 1,\n    \"host\": \"h\"\n  }\n}\n",
		},
		{
			name:  "a document with the marks another system leaves",
			src:   "\ufeffa: 1\r\nb:\r\n  - x # one\r\n",
			patch: `{"a":{"c":2},"b":["x","w"],"d":3}`,
			want:  "\ufeffa:\r\n  c: 2\r\nb:\r\n  - x # one\r\n  - w\r\nd: 3\r\n",
		},
		{name: "nothing yet", src: "", patch: `{"a":{"b":[1,2]}}`, want: "a:\n  b:\n    - 1\n    - 2\n"},
		{name: "only comments", src: "# Mine.\n---\n", patch: `{"a":1}`, want: "# Mine.\n---\na: 1\n"},
		{name: "an empty mapping", src: "# Mine.\n{}  # none\n", patch: `{"a":1}`, want: "# Mine.\n  # none\na: 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := yamledit.Merge([]byte(tc.src), object(t, tc.patch))
			if err != nil {
				t.Fatalf("Merge: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("got\n%s\nwant\n%s", visible(string(got)), visible(tc.want))
			}
		})
	}
}

// A patch that asks for what is there hands the very same bytes back, so nothing is written, and
// nobody is told of a change, for it.
func TestMergeOfWhatIsThereChangesNothing(t *testing.T) {
	const src = "a: 8.0\nb:   'x'\nc: [1,  2]\nd: {e:   null}\nf: 0x10\ng: 2026-01-01\n"
	for _, patch := range []string{
		`{}`, `{"a":8}`, `{"b":"x"}`, `{"c":[1,2]}`, `{"d":{}}`, `{"f":16}`,
		`{"none":null}`, `{"none":{"at":{"all":null}}}`,
	} {
		got, err := yamledit.Merge([]byte(src), object(t, patch))
		if err != nil || string(got) != src {
			t.Errorf("%s: got %q, %v, want the same bytes", patch, got, err)
		}
	}
}

// What one place of the text means in another can't be seen where a change is made, so a document
// that holds any of it is a person's to change, and the refusal names the place.
func TestMergeLeavesToAPersonWhatItCannotChangeForSure(t *testing.T) {
	for _, tc := range []struct{ name, src, why string }{
		{"a part others repeat", "x: 1\na: &shared {b: 1}\nc: *shared\n", "line 2 names a part that others repeat (&shared)"},
		{"a merge key", "x: 1\na:\n  <<: {b: 1}\n", "line 3 merges another part of the document in (<<)"},
		{"a tag", "x: 1\na: !!str 8\n", "line 2 says what type a value is (!!str)"},
		{"a key that is a list", "x: 1\n[a, b]: 1\n", "line 2 has a key that is no name"},
		{"a name given twice", "x: 1\ny: 2\nx: 3\n", "line 3 gives x a second time"},
		{"a comment in brackets", "x: 1\ny: [\n  a, # one\n  b\n]\n", "line 2 holds a comment within brackets"},
		{"a lone carriage return", "x: 1\ra: 2\r", "it ends a line with something other than a line feed"},
		{"a line separator", "x: 1\na: \"b\u2028c\"\n", "it ends a line with something other than a line feed"},
		{"UTF-16", "\xff\xfex\x00:\x00 \x001\x00\n\x00", "it isn't written in UTF-8"},
		{"a text that ends without an end of line", "x: 1\nw: |\n  text", "written in a way that can't be changed for sure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := yamledit.Merge([]byte(tc.src), object(t, `{"y":["b"],"z":1}`))
			var byHand *yamledit.ByHandError
			if !errors.As(err, &byHand) || !strings.Contains(byHand.Why, tc.why) {
				t.Errorf("got %v, want a refusal that says %q", err, tc.why)
			}
		})
	}
}

// Which items of a list move takes a look at each pair of them, so of a list far longer than any setting's
// a person is asked to change it, at once, where the look would take a node's memory.
func TestMergeLeavesAListTooLongToLookThrough(t *testing.T) {
	const items = 20_000
	is := make([]any, items)
	for i := range is {
		is[i] = "y"
	}
	_, err := yamledit.Merge([]byte("a:\n"+strings.Repeat("- x\n", items)), map[string]any{"a": is})
	var byHand *yamledit.ByHandError
	if !errors.As(err, &byHand) || !strings.Contains(byHand.Why, "too long") {
		t.Errorf("got %v, want a refusal for the length of the list", err)
	}
}

// A document that isn't one is no change to make by hand: it has to be put right first.
func TestMergeRefusesWhatIsNoSettingsDocument(t *testing.T) {
	for _, src := range []string{"a: [1\n", "- a\n", "just words\n"} {
		_, err := yamledit.Merge([]byte(src), map[string]any{"a": 1})
		var byHand *yamledit.ByHandError
		if err == nil || errors.As(err, &byHand) {
			t.Errorf("%q: got %v, want an error that is no ByHandError", src, err)
		}
	}
}

func FuzzMerge(f *testing.F) {
	f.Add("a: 1 # x\nb:\n  - c\n  # d\n  - e\n", `{"a":{"b":2},"b":["c","f"]}`)
	f.Add("? a\n: b\nc: {d, e: f}\n", `{"a":null,"c":{"d":1}}`)
	f.Add("a: |2\n    b\n   c\nd: >+\n  e\n\n", `{"a":"x","d":null}`)
	f.Add("{\"a\":\"b\",\"c\":[1,2,]}", `{"c":[2],"d":"e"}`)
	f.Add("--- # x\n{}\n...\n", `{"a":[]}`)
	f.Add("a:\n- b: 1\n\n  c: 'd''e'\n-\n", `{"a":[null,{"b":1}]}`)
	f.Fuzz(func(t *testing.T, src, patchText string) {
		var patch map[string]any
		if json.Unmarshal([]byte(patchText), &patch) != nil {
			return
		}
		got, err := yamledit.Merge([]byte(src), patch)
		if err != nil {
			return
		}
		again, err := yamledit.Merge(got, patch)
		if err != nil || string(again) != string(got) {
			t.Errorf("%q with %s is %q, and with it once more %q, %v", src, patchText, got, again, err)
		}
	})
}

// object is text as the JSON object it is.
func object(t *testing.T, text string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
	return v
}

// visible is text with what a terminal doesn't show spelled out.
func visible(text string) string {
	return strings.NewReplacer("\r", `\r`, "\t", `\t`, " \n", "·\n", "\ufeff", `\ufeff`).Replace(text)
}

// holds is what the YAML document text holds once patch is applied to it, as JSON.
func holds(t *testing.T, text string, patch map[string]any) string {
	t.Helper()
	var v any
	if err := yaml.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("read %q: %v", text, err)
	}
	out, err := json.Marshal(mergepatch.Apply(v, patch))
	if err != nil {
		t.Fatalf("encode what %q holds: %v", text, err)
	}
	return string(out)
}
