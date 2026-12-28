package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/opkey"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
)

// A PERSON SPEAKS IN A MEET, FROM THE ROUTE TO ITS AGENTS AND ITS PAGE.
//
// The meet is open and neither of its two seats has a run any more, so its next
// message starts a turn of each. What a person says through
// `/operator/act/steer_meet` opens both turns, told as a person's nobody there waits
// for, and is read back as that person's by the question the meet's page asks. Sent
// again under its key, it is the same message.
//
// Mutations: deliver it to no member and neither turn starts; name no kind on its wake
// and a turn takes it for a colleague's; publish no row and the page never shows it;
// give a request sent again an id of its own and the meet has two messages.
func TestAPersonSpeaksInAMeetThroughTheActRoute(t *testing.T) {
	t.Parallel()
	n := startWith(t, func(doc string) string {
		return strings.Replace(doc, ceoSeat, ceoSeat+"  - name: CTO\n    handle: cto\n    llm: [scripted, coder]\n", 1)
	})
	waitForSeat(t, n, "ceo")
	waitForSeat(t, n, "cto")

	meets, now := meet.NewStore(n.engine.Backends().Fleet), time.Now()
	open, _, err := meet.Open(uuid.New(), meet.Call{Caller: meet.Caller{Seat: "ceo", TurnID: uuid.NewString()},
		Summary: "the release date"}, []meet.Participant{{Seat: "cto", State: meet.StateCalled}}, now)
	if err == nil {
		open, _, err = open.Join("cto", meet.HowRun, "", uuid.NewString(), now)
	}
	if err == nil {
		err = meets.Create(t.Context(), open)
	}
	if err != nil {
		t.Fatalf("the meet: %v", err)
	}

	const words = "Ship on Monday, since the customer is closed on Friday."
	key := uuid.Must(uuid.NewV7()).String()
	say := func() int {
		t.Helper()
		status, raw := bearer(t, n, http.MethodPost, "/operator/act/"+builtin.SteerMeetTool,
			map[string]any{"args": map[string]any{"meet_id": open.ID.String(), "message": words}},
			map[string]string{opkey.Header: key})
		var answer struct {
			Outcome string `json:"outcome"`
			Receipt struct {
				Seq int `json:"seq"`
			} `json:"receipt"`
		}
		if status != http.StatusOK || json.Unmarshal(raw, &answer) != nil || answer.Outcome != "pending" {
			t.Fatalf("POST /operator/act/%s answered %d: %s; want the message pending", builtin.SteerMeetTool,
				status, raw)
		}
		return answer.Receipt.Seq
	}
	seq := say()

	me := iam.TokenLogin("e2e")
	for _, seat := range []string{"CEO", "CTO"} {
		waitFor(t, "the "+seat+"'s turn to open with what the person said", func() bool {
			return n.model.opened(seat, words, types.MeetPersonSaid(me))
		})
	}

	if again := say(); again != seq {
		t.Errorf("the request sent again is message %d, want %d, the one it was", again, seq)
	}
	if m, err := meets.Get(t.Context(), open.ID); err != nil || m.Steered != 1 {
		t.Errorf("the meet has taken %d messages from people, %v; want the one", m.Steered, err)
	}

	conn, asked := n.dial(t), int64(0)
	var said []queries.MeetMessage
	waitFor(t, "the meet's page to show the person's message", func() bool {
		asked++
		data, code, _ := ask(t, conn, asked, "meet", map[string]any{"id": open.ID.String()})
		var page queries.MeetAnswer
		if code != "" || json.Unmarshal(data, &page) != nil {
			t.Fatalf("the meet's page was answered %q: %s", code, data)
		}
		said = said[:0]
		for _, m := range page.Messages {
			if m.FromKind != "" {
				said = append(said, m)
			}
		}
		return len(said) > 0
	})
	if len(said) != 1 || said[0].Seq != seq || said[0].From != me || said[0].FromKind != string(iam.ActorOperator) ||
		said[0].Words != words || said[0].TurnID != "" {
		t.Errorf("the meet's page shows %+v of people; want message %d of %s, said in no turn", said, seq, me)
	}
}

// opened reports whether an executor run of the seat its prompt introduces as name was
// opened with every one of texts.
func (m *scriptedModel) opened(name string, texts ...string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, phase := range m.calls {
		handed := phase == "execute" && strings.Contains(m.systems[i], "You are **"+name+"**")
		for _, text := range texts {
			handed = handed && strings.Contains(m.prompts[i], text)
		}
		if handed {
			return true
		}
	}
	return false
}
