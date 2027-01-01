package worklet_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A REMARK IS REWRITTEN BY WHOEVER MADE IT AND BY NOBODY ELSE. The authority
// table admits an admin beside the author, since it answers removal and edit
// alike; the WRITE is narrower, for internal/doclet's reason: a remark
// somebody else rewrote is attributed to a person who did not make it, quoted
// in its wake. So the writer refuses against the row it read, whatever grants
// the caller holds.
func TestOnlyACommentsAuthorMayEditIt(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	created := r.createTask("who owns the rollback")
	asked := "bob"
	if _, err := r.writer.UpdateTask(t.Context(), "op-ask", created.ID, "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Comment: &worklet.Comment{
			ID: "cm-1", Task: created.ID, Author: "ana",
			AuthorKind: worklet.AuthorHuman, Body: "who owns the rollback?",
			Ask: asked, Mentions: []string{"bob"}, CreatedAt: wednesday,
		}}, worklet.ChangeComment, nil); err != nil {
		t.Fatalf("comment: %v", err)
	}
	r.drain()

	// SOMEBODY ELSE, however they are authorised.
	bob := r.writer.As("bob", worklet.AuthorHuman, worklet.Provenance{})
	if _, err := bob.EditComment(t.Context(), "op-bob", created.ID, "ENG",
		"cm-1", "platform owns it", nil); !errors.Is(err, worklet.ErrNotAuthor) {
		t.Fatalf("bob rewrote ana's remark: %v", err)
	}

	// THE AUTHOR, and the edit keeps everything the remark was besides its
	// words: the question it asked and who it woke.
	if _, err := r.writer.EditComment(t.Context(), "op-ana", created.ID, "ENG",
		"cm-1", "who owns the rollback now?", nil); err != nil {
		t.Fatalf("ana's own edit: %v", err)
	}
	r.drain()
	detail, err := r.reader.Task(t.Context(), created.ID,
		worklet.DetailWants{Comment: "cm-1"},
		statelog.Freshness{Level: statelog.ReadStale})
	if err != nil || len(detail.Comments) != 1 {
		t.Fatalf("read the comment: %v (%d)", err, len(detail.Comments))
	}
	got := detail.Comments[0]
	if got.Body != "who owns the rollback now?" {
		t.Errorf("the remark reads %q after its author's edit", got.Body)
	}
	if got.Ask != asked || len(got.Mentions) != 1 || got.Author != "ana" {
		t.Errorf("the edit rewrote more than the words: %+v", got)
	}
	if got.UpdatedAt.IsZero() {
		t.Errorf("an edited remark carries no edit instant: %+v", got)
	}

	// AND A REMARK THAT IS NOT THERE is not one anybody wrote.
	if _, err := r.writer.EditComment(t.Context(), "op-ghost", created.ID,
		"ENG", "cm-9", "anything", nil); !errors.Is(err, worklet.ErrNoComment) {
		t.Errorf("an edit to a comment that does not exist answered %v", err)
	}
}

// A QUESTION THAT CARRIES AN ACT KEEPS THE WORDS IT WAS ASKED IN (ADR-0125):
// they are what its approving choice approves, so not even its author rewrites
// them, before the answer or after it, and the refusal says what to do instead:
// a question that is closed can't be withdrawn any more.
//
// Mutation: drop the act's case in EditComment, and the thread shows another
// command than the one the choice runs; say the same of an open question and a
// closed one, and the asker is sent to a tool that refuses it.
func TestAQuestionThatCarriesAnActIsNeverRewritten(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	assign(t, r, "run", "ana")
	const asked = "May I run `df -h` on api-1?"
	for _, id := range []string{"c-act", "c-moot"} {
		askOn(t, r, "op-"+id, "run", worklet.Comment{
			ID: id, Task: "run", Author: "dev", AuthorKind: worklet.AuthorAgent,
			Body: asked, Ask: "ana", Decision: decisionFixture(), CreatedAt: wednesday,
			Act: &delegated.Act{Kind: delegated.KindSSHOperate, Approve: "ship", Host: "api-1",
				Digest: strings.Repeat("ab", 32)},
		})
	}
	dev := r.writer.As("dev", worklet.AuthorAgent, aTurnNobodyWoke())
	holds := func(id, when, instead string) {
		t.Helper()
		_, err := dev.EditComment(t.Context(), "op-edit-"+when, "run", "ENG", id,
			"May I run `uptime` on api-1?", nil)
		if !errors.Is(err, worklet.ErrInvalid) ||
			!strings.HasSuffix(worklet.Sentence(err), "they stay as they were asked: "+instead) {
			t.Fatalf("%s, an edit of a question that carries an act: %v, want it refused, and sent to: %s",
				when, err, instead)
		}
		r.drain()
		detail, err := r.reader.Task(t.Context(), "run", worklet.DetailWants{Comment: id},
			statelog.Freshness{Level: statelog.ReadStale})
		if err != nil || len(detail.Comments) != 1 {
			t.Fatalf("read the question: %v (%d)", err, len(detail.Comments))
		}
		if got := detail.Comments[0].Body; got != asked {
			t.Errorf("%s, the question reads %q, want the words it was asked in", when, got)
		}
	}
	holds("c-act", "open", "its asker withdraws it, saying why, and asks again")
	answers := "c-act"
	if _, err := r.writer.UpdateTask(t.Context(), "op-answer", "run", "ENG", worklet.NoIfMatch,
		worklet.TaskPatch{Comment: &worklet.Comment{ID: "c-no", Task: "run", Author: "ana",
			AuthorKind: worklet.AuthorHuman, Body: "not today", Answers: &answers,
			CreatedAt: wednesday}}, worklet.ChangeComment, nil); err != nil {
		t.Fatalf("answer the question: %v", err)
	}
	r.drain()
	const closed = "it is closed, so its asker asks again"
	holds("c-act", "answered", closed)
	if _, err := dev.ResolveComment(t.Context(), "op-resolve", "run", "ENG", "c-moot", nil, nil); err != nil {
		t.Fatalf("close the other question: %v", err)
	}
	r.drain()
	holds("c-moot", "withdrawn", closed)
}
