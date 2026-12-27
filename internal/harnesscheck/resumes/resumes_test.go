package resumes

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

// session is a prompt, a call, its result and a reply of too few words to tell.
func session(answers string, requests ...Request) Session {
	return Session{Name: "a call", Answers: answers, Requests: requests, Lines: []string{
		`{"type":"user","message":{"content":"a prompt mark1end"}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"x1","name":"Bash","input":{}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"x1","content":"ok mark3end"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"z"}]}}`}}
}

// request is what a resume of [session] asks, its call answered with result.
func request(result string) []byte {
	return []byte(`{"messages":[{"role":"user","content":"a prompt mark1end"},{"role":"assistant","content":` +
		`[{"type":"tool_use","id":"x1","name":"Bash","input":{}}]},{"role":"user","content":` +
		`[{"type":"tool_result","tool_use_id":"x1","content":"` + result + `"}]}]}`)
}

// A RESULT IS HELD BY ITS WORDS, NOT ITS CALL'S ID: a request that leaves one out
// holds the harness's own words under that id, and reads as leaving it out.
//
// Mutation: read a result by its call's id, and the stand-in's reads as held.
func TestAResultIsHeldByItsWords(t *testing.T) {
	t.Parallel()
	for result, want := range map[string]string{"ok mark3end": "hhh.",
		"[Tool result missing due to internal error]": "hhl."} {
		if got, err := session("ssss").HeldBy(request(result)); err != nil || got != want {
			t.Errorf("a request answering %q holds %q (%v), want %q", result, got, err, want)
		}
	}
	if _, err := session("ssss").HeldBy([]byte(`[]`)); err == nil {
		t.Error("a body that is no request is read as one")
	}
}

// ONE RECORD CALLED WRONGLY IS NAMED, either way, and so is one the newest
// recorded release sent and this one leaves out: what turns the daily check red.
// An older release's request is no measure of a newer's.
//
// Mutation: drop any one comparison, and its case names nothing.
func TestARecordCalledWronglyIsNamed(t *testing.T) {
	t.Parallel()
	older := Request{By: []string{"2.1.9 default"}, Held: "hhh."}
	newer := Request{By: []string{"2.1.10 default", "2.1.10 off"}, Held: "hhl."}
	for name, c := range map[string]struct {
		session Session
		held    string
		want    []string
	}{
		"as answered": {session("ssss"), "hhh.", nil},
		"said to be sent": {session("ssss"), "hhl.",
			[]string{"the model is wrong: record 3 is said to be sent, and the request leaves it out"}},
		"said not to be": {session("ssns"), "hhh.",
			[]string{"the model is wrong: record 3 is said not to be sent, and the request holds it"}},
		"said to be sent, and left out before": {session("ssss", newer), "hhl.",
			[]string{"the model is wrong: record 3 is said to be sent, and the request leaves it out"}},
		"left out before": {session("ssns", newer), "hhh.",
			[]string{"changed since 2.1.10: record 3 was left out, and the request holds it"}},
		"left out by the model alone": {session("snss", newer), "hhh.", nil},
		"cannot tell":                 {session("ss?s"), "hhl.", nil},
		"sent by the newest recorded": {session("ss?s", older), "hhl.",
			[]string{"changed since 2.1.9: record 3 was sent, and the request leaves it out"}},
		"left out by the newest recorded": {session("ss?s", older, newer), "hhl.", nil},
		"of another number of lines":      {session("sss"), "hhh.", []string{"4 lines, 3 answers and 4 records read of the request"}},
	} {
		if got := c.session.Differs("default", c.held); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A RELEASE RECORDED IS THE NEWEST THERE IS, and takes no other's place: its
// request joins those alike, or stands apart, and recorded again it is there once.
//
// Mutation: append without taking the old one out, and the second recording holds
// it twice.
func TestARecordedReleaseTakesNoOthersPlace(t *testing.T) {
	t.Parallel()
	s := session("ss?s", Request{By: []string{"2.1.9 default"}, Held: "hhh."})
	s.Record("2.1.10 default", "hhl.")
	s.Record("2.1.10 off", "hhh.")
	s.Record("2.1.10 off", "hhl.")
	want := []Request{{By: []string{"2.1.10 default", "2.1.10 off"}, Held: "hhl."},
		{By: []string{"2.1.9 default"}, Held: "hhh."}}
	if !reflect.DeepEqual(s.Requests, want) {
		t.Errorf("the recording holds %+v, want %+v", s.Requests, want)
	}
	var file bytes.Buffer
	if err := Write(&file, []Session{s}); err != nil {
		t.Fatal(err)
	}
	var back Session
	if err := json.Unmarshal(file.Bytes(), &back); err != nil || !reflect.DeepEqual(back, s) {
		t.Errorf("the file reads back as %+v (%v), want %+v", back, err, s)
	}
}
