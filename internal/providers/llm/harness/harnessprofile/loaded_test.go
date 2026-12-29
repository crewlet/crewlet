package harnessprofile

import (
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
)

// countedReads is a reader of loads that counts them by what each was asked for, and refuses
// overrides without a binary.
func countedReads() (read func(string, map[string]any) (Profile, error), times map[string]int) {
	var mu sync.Mutex
	times = map[string]int{}
	return func(name string, overrides map[string]any) (Profile, error) {
		mu.Lock()
		defer mu.Unlock()
		times[fmt.Sprintf("%s %#v", name, overrides)]++
		if overrides["binary"] == nil {
			return Profile{}, errors.New("refused")
		}
		return Profile{WrittenFor: name}, nil
	}, times
}

// EACH LOAD IS READ ONCE, a refused one too, however often and by however many at a time it is asked for.
//
// Mutation: read at every load, or forget the refused ones.
func TestTheSameLoadIsReadOnce(t *testing.T) {
	t.Parallel()
	read, times := countedReads()
	var memo loadMemo
	var asking sync.WaitGroup
	for range 8 {
		for _, name := range []string{"one", "two"} {
			for _, overrides := range []map[string]any{
				nil, {"binary": "a"}, {"binary": "a", "env": map[string]any{"A": "1", "B": []any{"x", 2, 0.5}}},
			} {
				asking.Go(func() {
					p, err := memo.load(name, overrides, read)
					if (err == nil) != (overrides != nil) || err == nil && p.WrittenFor != name {
						t.Errorf("load %s %v: %q, %v", name, overrides, p.WrittenFor, err)
					}
				})
			}
		}
	}
	asking.Wait()
	if len(times) != 6 {
		t.Errorf("read %v, want each of the six", times)
	}
	for what, n := range times {
		if n != 1 {
			t.Errorf("read %s %d times", what, n)
		}
	}
}

// LOADS ARE TOLD APART BY ALL THEY SAY: the harness, each key, each value and its kind.
//
// Mutation: remember a load by its overrides alone, or let what it says run together.
func TestLoadsThatDifferAreReadApart(t *testing.T) {
	t.Parallel()
	read, times := countedReads()
	var memo loadMemo
	for _, name := range []string{"one", "two"} {
		for _, overrides := range []map[string]any{
			{"binary": "1"}, {"binary": 1}, {"binary": true}, {"binary": "true"},
			{"binary": "\xfe"}, {"binary": "\xff"}, {"binary": []any{"a", "b"}}, {"binary": []any{"a b"}},
			{"binary": []any{1, 2}}, {"binary": []any{12}}, {"binary": []any{[]any{1}, 2}}, {"binary": 0.5},
			{"binary": map[string]any{"a": "b"}}, {"binary": map[string]any{"a": nil}}, {"binary": map[string]any{}},
		} {
			if _, err := memo.load(name, overrides, read); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(times) != 30 {
		t.Errorf("read %d of 30 loads: %v", len(times), times)
	}
}

// OVERRIDES THAT HOLD MORE THAN A DOCUMENT CAN are read each time: a pointer is told by an address, and what is
// there may change.
//
// Mutation: remember them by their text too.
func TestAPointerInTheOverridesIsReadEachTime(t *testing.T) {
	t.Parallel()
	binary := "one"
	overrides := map[string]any{"env": map[string]any{"A": []any{&binary}}, "binary": "x"}
	read := func(string, map[string]any) (Profile, error) { return Profile{WrittenFor: binary}, nil }
	var memo loadMemo
	for _, binary = range []string{"one", "two"} {
		if p, err := memo.load("claude-code", overrides, read); err != nil || p.WrittenFor != binary {
			t.Errorf("loaded %q where the pointer holds %q (%v)", p.WrittenFor, binary, err)
		}
	}
}

// WHAT IS REMEMBERED STAYS WITHIN ITS LIMIT, however many drafts of an entry are checked.
//
// Mutation: forget nothing.
func TestTheMemoOfLoadsIsBounded(t *testing.T) {
	t.Parallel()
	read, times := countedReads()
	var memo loadMemo
	for i := range 3 * loadLimit {
		if _, err := memo.load("one", map[string]any{"binary": i}, read); err != nil {
			t.Fatal(err)
		}
		if len(memo.made) > loadLimit {
			t.Fatalf("remembers %d loads after %d, the limit is %d", len(memo.made), i+1, loadLimit)
		}
	}
	if len(times) != 3*loadLimit {
		t.Errorf("read %d of %d loads", len(times), 3*loadLimit)
	}
}

// A LOAD THAT WAS REMEMBERED IS THE LOAD ITSELF, for every harness in each form an entry is asked for in, and
// what one caller writes into its copy reaches no other.
//
// Mutation: hand out what is remembered, or have a copy turn an empty list into none.
func TestARememberedLoadIsTheLoadItself(t *testing.T) {
	t.Parallel()
	for _, name := range BuiltinNames() {
		for _, overrides := range []map[string]any{
			nil, {"binary": "/opt/tool"}, {"web_tools": string(WebToolsDenied)}, {"web_tools": string(WebToolsSearch)},
			{"binary": "/opt/tool", "env": map[string]any{"A": "1"}, "version_args": []any{}, "text_paths": []any{}},
			{"no_such_field": 1},
		} {
			want, refusal := read(name, overrides)
			for range 2 {
				got, err := Load(name, overrides)
				if fmt.Sprint(err) != fmt.Sprint(refusal) || !reflect.DeepEqual(got, want) {
					t.Fatalf("%s with %v: loaded %+v (%v), read %+v (%v)", name, overrides, got, err, want, refusal)
				}
				if err != nil {
					continue
				}
				got.Env = map[string]string{"B": "2"}
				for i := range got.CompleteArgs {
					got.CompleteArgs[i] = "written by a caller"
				}
				for key := range got.ConfigEnv {
					got.ConfigEnv[key] = "written by a caller"
				}
			}
		}
	}
}

// LOAD ITSELF REMEMBERS: asked again, it does a small part of the work that a reading is.
//
// Mutation: have Load read each time.
func TestLoadRemembersWhatItRead(t *testing.T) { // not parallel: it counts the process's allocations
	overrides := map[string]any{"binary": "/opt/asked-again"}
	load := func(load func(string, map[string]any) (Profile, error)) func() {
		return func() {
			if _, err := load("claude-code", overrides); err != nil {
				t.Fatal(err)
			}
		}
	}
	reading, again := testing.AllocsPerRun(2, load(read)), testing.AllocsPerRun(2, load(Load))
	if again*10 > reading {
		t.Errorf("loading the same again allocates %v times, a reading %v", again, reading)
	}
}
