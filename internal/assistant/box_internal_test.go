package assistant

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/boxrun"
)

// A READ THAT NAMES A FILE OF A BOX THAT IS GONE IS MADE AGAIN: the same read, asked for
// twice in one box, is answered from the first, and in the turn's next box it would send
// the model to a file that is not there.
//
// Mutation: answer from the first whatever the box, and the next one is.
func TestAReadThatNamesAFileOfABoxThatIsGoneIsMadeAgain(t *testing.T) {
	t.Parallel()
	b := newTurnBox(&boxFiles{})
	s := &surface{t: &turn{box: b}, reads: map[string]earlierRead{}}
	b.run.Store(1)
	s.remember("whole", catalog.Result{Model: "all of it"})
	s.remember("cut", catalog.Result{Model: "the beginning", Whole: "/tmp/answers/1.json"})
	for run, there := range map[int64]bool{1: true, 2: false} {
		b.run.Store(run)
		if model, ok := s.answered("whole"); !ok || model != "all of it" {
			t.Errorf("in box %d a read that names no file is answered %q, %v", run, model, ok)
		}
		if _, ok := s.answered("cut"); ok != there {
			t.Errorf("in box %d a read that names a file of the first is answered from it: %v, want %v", run, ok, there)
		}
	}
}

// A STEP OF THE BOX SAYS THAT IT IS ONE, in the engine's words, whatever the model wrote,
// and no more of what it wrote than a line without a secret.
//
// Mutation: show the model's words alone, and a step could pass for a Crewlet tool's.
func TestAStepOfTheBoxSaysThatItIsOne(t *testing.T) {
	t.Parallel()
	secret := "sk-ant-api03-" + strings.Repeat("x", 40)
	for want, call := range map[string]struct {
		name string
		args map[string]any
	}{
		"In its box: Count the tasks":     {"Bash", map[string]any{"description": "Count the tasks", "command": "wc -l tasks"}},
		"In its box: wc -l tasks":         {"bash", map[string]any{"description": " ", "command": "wc -l tasks"}},
		"In its box: changed /work/a.txt": {"Edit", map[string]any{"file_path": "/work/a.txt"}},
		"In its box: wrote /work/b.txt":   {"write", map[string]any{"path": "/work/b.txt"}},
		"In its box: ls /work":            {"ls", map[string]any{"path": "/work"}},
		"In its box: find":                {"find", nil},
	} {
		if got := strings.TrimSpace(boxLabel(call.name, call.args)); got != want {
			t.Errorf("%s with %v is %q, want %q", call.name, call.args, got, want)
		}
	}
	got := boxLabel("Bash", map[string]any{"command": "echo " + secret + "\n" + strings.Repeat("é", 400)})
	if strings.Contains(got, secret) || strings.Contains(got, "\n") || len(got) > boxLabelBytes+len("In its box: ")+len("…") ||
		!utf8.ValidString(got) {
		t.Errorf("a long command with a secret is %q, of %d bytes", got, len(got))
	}
}

// AN ANSWER GOES ON WITHOUT ITS FILE where the box does not take it: at once where no box
// runs, which nothing is wrong with, and else after a moment, said in the log. A file that
// did cross is named as it lies there, and no two alike.
//
// Mutation: wait for the box without an end, and the model waits with it.
func TestAnAnswerGoesOnWithoutItsFile(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		give   func(context.Context, string, []byte) error
		want   []string
		logged bool
	}{
		"it is there":      {func(context.Context, string, []byte) error { return nil }, []string{"/tmp/answers/1.json", "/tmp/answers/2.txt"}, false},
		"no box runs":      {(&boxrun.Puts{}).Put, []string{"", ""}, false},
		"the disk is full": {func(context.Context, string, []byte) error { return errors.New("no space left on device") }, []string{"", ""}, true},
		"it never ends": {func(ctx context.Context, _ string, _ []byte) error {
			<-ctx.Done()
			return ctx.Err()
		}, []string{"", ""}, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var said bytes.Buffer
				b := newTurnBox(&boxFiles{})
				b.give = tc.give
				(&turn{svc: &Service{log: slog.New(slog.NewTextHandler(&said, nil))}}).in(b)
				b.laid()
				start := time.Now()
				take := b.taking(t.Context())
				for i, kind := range []string{"json", "txt"} {
					if got := take(kind, []byte("an answer")); got != tc.want[i] {
						t.Errorf("it lies at %q, want %q", got, tc.want[i])
					}
				}
				if took := time.Since(start); took > 2*boxPutTimeout {
					t.Errorf("two answers waited %v", took)
				}
				if logged := strings.Contains(said.String(), "assistant_answer_not_in_box"); logged != tc.logged {
					t.Errorf("the log says %q", said.String())
				}
			})
		})
	}
	if (*turnBox)(nil).taking(t.Context()) != nil || (*turnBox)(nil).offered() != nil {
		t.Error("a turn without a box offers one, or takes files into it")
	}
	b := inConversation(&boxFiles{}, uuid.New())
	b.laid()
	b.left(nil, "")
	if b.taking(t.Context()) != nil {
		t.Error("files are taken into a box that has gone")
	}
}

// inConversation is a turn of a person who holds Worklet, with its side of its boxes.
func inConversation(files *boxFiles, conversation uuid.UUID) *turnBox {
	b := newTurnBox(files)
	(&turn{id: uuid.New(), conversation: conversation,
		person: iam.Principal{Grants: []iam.Grant{iam.GrantWorklet}}}).in(b)
	return b
}

// has is what the next turn of a conversation begins with.
func (f *boxFiles) has(conversation uuid.UUID) string {
	return string(f.of(inConversation(f, conversation).t).archive)
}

// A CONVERSATION'S FILES WAIT AN HOUR FOR ITS NEXT QUESTION, each time anew, and no longer:
// a node would else fill up with conversations that nobody goes on with.
//
// Mutation: start no clock, and they stay; leave the last one's running where newer files
// take their place, and those go with it.
func TestAConversationsFilesWaitAnHour(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		files, conversation := &boxFiles{}, uuid.New()
		inConversation(files, conversation).left([]byte("first"), "")
		time.Sleep(boxFilesKept - time.Second)
		inConversation(files, conversation).left([]byte("second"), "")
		time.Sleep(boxFilesKept - time.Second)
		if got := files.has(conversation); got != "second" {
			t.Errorf("a second before its hour is over the conversation has %q", got)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := files.has(conversation); got != "" || files.held != 0 {
			t.Errorf("after its hour it has %q, and the node holds %d bytes", got, files.held)
		}
	})
}

// A NODE HOLDS SO MUCH OF ALL ITS CONVERSATIONS AND NO MORE: past that, the one that was
// left or read longest ago goes first.
//
// Mutation: drop none, and it holds more; drop the newest, or do not count a read, and
// another one is gone.
func TestANodeDropsTheFilesLeastUsed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		files := &boxFiles{}
		defer files.close()
		var conversations []uuid.UUID
		for range boxFilesHeld / boxFilesBytes {
			conversations = append(conversations, uuid.New())
		}
		whole := make([]byte, boxFilesBytes)
		for _, id := range conversations {
			inConversation(files, id).left(whole, "")
			time.Sleep(time.Second)
		}
		// The first is read again, so the second is the longest unused.
		if files.has(conversations[0]) == "" {
			t.Fatal("the files of as many conversations as a node holds are not there")
		}
		time.Sleep(time.Second)
		more := uuid.New()
		inConversation(files, more).left([]byte("one byte more"), "")
		for i, id := range append(conversations, more) {
			if gone := files.has(id) == ""; gone != (i == 1) {
				t.Errorf("the files of conversation %d are gone: %v", i, gone)
			}
		}
		if files.held > boxFilesHeld {
			t.Errorf("the node holds %d bytes, over %d", files.held, boxFilesHeld)
		}
	})
}

// A NODE THAT STOPS HOLDS NOTHING, nor what an answer that is still ending leaves: its
// timer would run on with nobody to stop it.
//
// Mutation: drop what is there and keep what comes, and the last one stays.
func TestAClosedNodeKeepsNoFiles(t *testing.T) {
	t.Parallel()
	files, before, after := &boxFiles{}, uuid.New(), uuid.New()
	inConversation(files, before).left([]byte("before"), "")
	files.close()
	inConversation(files, after).left([]byte("after"), "")
	if files.has(before) != "" || files.has(after) != "" || len(files.kept) != 0 || files.held != 0 {
		t.Errorf("it holds %d conversations' files, of %d bytes", len(files.kept), files.held)
	}
}

// WHAT A RUN BEGINS WITH IS READ BY ITS TURN, whether its model opens a file or not: whose
// words the files may hold and the apps they were read through are the turn's from then on,
// and are left with what it leaves in turn.
//
// Mutation: pass on the files alone, or without one of these, and the next turn lacks it.
func TestWhatARunBeginsWithIsReadByItsTurn(t *testing.T) {
	t.Parallel()
	files, conversation := &boxFiles{}, uuid.New()
	defer files.close()
	first := inConversation(files, conversation)
	first.t.taintedBy(provenance.SourceExecutor, "")
	first.t.toldOf(provenance.SourceAPIAnswer)
	first.t.used([]string{string(iam.GrantWorklet)})
	first.left([]byte("files"), "")
	for range 2 {
		next := inConversation(files, conversation)
		next.begun = files.of(next.t)
		if got := string(next.laid()); got != "files" {
			t.Fatalf("the run begins with %q", got)
		}
		if next.t.outside != provenance.SourceExecutor || next.t.told != provenance.SourceAPIAnswer ||
			len(next.t.appsNow()) != 1 || next.t.pageRead != "" {
			t.Errorf("its turn read %q and %q through %v, told of %q", next.t.outside, next.t.pageRead, next.t.appsNow(), next.t.told)
		}
		next.left([]byte("files"), "")
	}
}
