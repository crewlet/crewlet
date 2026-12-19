package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
)

// EACH HARNESS IS HANDED THE NOTE AS IT READS A STOP HOOK'S ANSWER: Antigravity
// CLI's agent goes on at `{"decision":"continue"}`, Muse Code's at a block cut
// to the 16,384 bytes it reads of a hook, saying so; the note's number is kept
// and the turn beaten, and the next Stop ends that beat before it asks again.
//
// Mutations: agy handed a block; Muse's block written whole, or cut unsaid; a
// Stop that ends no beat.
func TestEachHarnessIsHandedTheNoteAsItReadsAStopHooksAnswer(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 20000)
	for _, tc := range []struct {
		name string
		hook func(context.Context, flags, io.Reader, io.Writer, io.Writer, func(string) string, stopAsk) int
		box  func(t *testing.T) (flags, string)
		env  func(string) string
		note string
		want func(t *testing.T, out string)
	}{
		{name: "agy", hook: agyHook, env: hookEnv, note: "Your command finished.",
			box: func(t *testing.T) (flags, string) { f, stop, _ := agyStopBox(t, 7); return f, stop },
			want: func(t *testing.T, out string) {
				if want := `{"decision":"continue","reason":"Your command finished."}`; out != want {
					t.Errorf("agy was answered %q, want %q", out, want)
				}
			}},
		{name: "muse", hook: museHook, env: museHoldEnv, note: long,
			box: func(t *testing.T) (flags, string) { return museStopBox(t), museStop },
			want: func(t *testing.T, out string) {
				var block map[string]string
				cut := fmt.Sprintf(noteCut, museAnswerBytes)
				if err := json.Unmarshal([]byte(out), &block); err != nil || len(out) > museAnswerBytes ||
					block["decision"] != "block" || !strings.HasSuffix(block["reason"], cut) ||
					!strings.HasPrefix(long, strings.TrimSuffix(block["reason"], cut)) ||
					len(block["reason"]) < museAnswerBytes/2 {
					t.Errorf("Muse was answered %d bytes (%v), want a block of the note's head within %d, saying so",
						len(out), err, museAnswerBytes)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, stop := tc.box(t)
				say, _ := json.Marshal(map[string]any{"do": "say", "say": tc.note, "said": 1})
				e := &bubbleEngine{answers: []engineAnswer{told(string(say))}}
				rig := &stopRig{}
				out, _ := fireOn(t.Context(), tc.hook, f, rig.ask(e), stop, tc.env)
				tc.want(t, out)
				if readSaid(f.say) != 1 || !reflect.DeepEqual(rig.beats, []int{0}) || rig.stopped != 1 {
					t.Errorf("said %d, beats %v, ended %d: want the number kept, one beat, the last ended",
						readSaid(f.say), rig.beats, rig.stopped)
				}
				e2 := &bubbleEngine{answers: []engineAnswer{told(`{"do":"end","why":"chosen"}`)}}
				if out, _ := fireOn(t.Context(), tc.hook, f, rig.ask(e2), stop, tc.env); out != "" {
					t.Errorf("told to end, the hook answered %q, want nothing", out)
				}
				if len(rig.beats) != 1 || rig.stopped != 2 || e2.all()[0].report.Said != 1 {
					t.Errorf("beats %v, ended %d: the next Stop ends the turn's beat and reports the note heard",
						rig.beats, rig.stopped)
				}
			})
		})
	}
}
