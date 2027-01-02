package notice_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/notice"
)

// A SERVER THAT WAITS IS SAID WITH WHAT TELLS IT FROM ANOTHER, and each is a notice of its own: two may call themselves the same, and one
// nothing at all.
//
// Mutations: name the notice after what the machine calls itself; leave out the characters; end a title in a colon with nothing after it.
func TestAServerThatWaitsToJoinIsSaidWithItsCharacters(t *testing.T) {
	t.Parallel()
	waits := func(join, title, characters string, since time.Time) notice.Notice {
		return notice.Notice{Class: notice.ClassNodeJoinWaiting, Subject: advisor.Subject{Kind: advisor.SubjectNode, Name: join}, Since: since,
			Title: title, Person: "Its own screen shows " + characters + ". Let it in under Settings › Nodes if that is the server you added, " +
				"and turn it away if nobody added one."}
	}
	later, last := notedAt.Add(time.Minute), notedAt.Add(time.Hour)
	got := notice.FromNodeJoins([]notice.WaitingServer{
		{Join: "cccccccc", Characters: "77QF-2M9D", Since: last},
		{Join: "bbbbbbbb", Name: "build-box", Characters: "0P3R-XX41", Since: notedAt},
		{Join: "aaaaaaaa", Name: "build-box", Characters: "K7QF-2M9D", Since: later},
	})
	want := []notice.Notice{
		waits("bbbbbbbb", "A server asks to join: build-box", "0P3R-XX41", notedAt),
		waits("aaaaaaaa", "A server asks to join: build-box", "K7QF-2M9D", later),
		waits("cccccccc", "A server asks to join", "77QF-2M9D", last),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the notices are\n%+v, want\n%+v", got, want)
	}
	// AND THEY ARE READ WITH EVERY OTHER NOTICE.
	if got := notice.Read(nil, notice.Alarms{}, nil, nil, nil, nil, want, last); !reflect.DeepEqual(got, want) {
		t.Errorf("the notices read are %+v, want those of the servers that wait", got)
	}
}
