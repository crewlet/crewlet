package ask

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// chatWithin bounds reading what was said in a thread, which a turn waits for before its
// agent begins (internal/agent/prefetch's ThreadTimeout).
const chatWithin = 5 * time.Second

// MostMessages is how many messages of a thread a program is asked for. An agent is shown
// about thirty ordinary ones, and those that say little make up the rest.
const MostMessages = 100

// maxMessage is how many characters one message may have. No chat takes a longer one, and
// a turn reads the first and the newest whole, so a text beyond it is no message's.
const maxMessage = 1 << 16

// ChatThreadQuestion asks for what was said in a thread, as the agent that was woken there.
type ChatThreadQuestion struct {
	Question
	Agent   Agent  `json:"agent"`
	Channel string `json:"channel"`

	// Thread is the message that the others are replies under. Most is how many are handed
	// over: that one, and the newest.
	Thread string `json:"thread"`
	Most   int    `json:"most"`
}

// ChatThreadAnswer is them, the oldest first.
type ChatThreadAnswer struct {
	Messages []ChatMessage `json:"messages"`

	// Older is how many are left out between the first and the others, and Short that the
	// newest are missing: the app lists a thread from its start, and it goes on.
	Older int  `json:"older,omitempty"`
	Short bool `json:"short,omitempty"`

	// Refused is that the agent's account may not read it.
	Refused *Refused `json:"refused,omitempty"`
}

// ChatMessage is what somebody said there.
type ChatMessage struct {
	// ID is what the event of it calls the message ([module.ChatPlace]).
	ID string `json:"id"`

	// By is the account that wrote it, as an agent's is named: which are the agent's own
	// is read off it. Name is for one that no account wrote, such as a workflow.
	By   string `json:"by,omitempty"`
	Name string `json:"name,omitempty" untrusted:"name"`

	Text string `json:"text,omitempty" untrusted:"fence"`

	// Files are the names of those that came with it.
	Files []string `json:"files,omitempty" untrusted:"name"`
}

// ChatThread has the program read, as agent, what was said in a thread of a channel. An
// app that lets the agent's account read none of it is a [*Refused].
func (a *Asker) ChatThread(ctx context.Context, agent, channel, thread string) (*ChatThreadAnswer, error) {
	asked, err := a.question(ctx, DoChatThread, chatWithin)
	if err != nil {
		return nil, err
	}
	who, err := a.agent(ctx, agent)
	if err != nil {
		return nil, err
	}
	answer := &ChatThreadAnswer{}
	may := allowed{agents: []string{agent}, within: chatWithin}
	question := ChatThreadQuestion{Question: asked, Agent: who, Channel: channel, Thread: thread, Most: MostMessages}
	if err := a.ask(ctx, DoChatThread, may, question, answer); err != nil {
		return nil, err
	}
	if answer.Refused != nil {
		return nil, answer.Refused
	}
	return answer, nil
}

func (c *ChatThreadAnswer) judge(*module.Definition) error {
	switch {
	case c.Refused != nil:
		return c.Refused.judge()
	case len(c.Messages) > MostMessages:
		return fmt.Errorf("has more than the %d messages it was asked for: keep the first and the newest, and count the "+
			"others as older", MostMessages)
	case c.Older < 0:
		return errors.New("leaves out fewer than no messages")
	}
	for i := range c.Messages {
		m := &c.Messages[i]
		m.Name = said(m.Name, maxTitle)
		switch {
		case !isWord(m.ID):
			return errors.New("has a message without its id")
		case m.By != "" && !isWord(m.By), m.By == "" && m.Name == "":
			return errors.New("has a message that does not say who wrote it: by, the account, or name where none did")
		case len([]rune(m.Text)) > maxMessage:
			return fmt.Errorf("has a message of more than %d characters", maxMessage)
		case len(m.Files) > maxOf:
			return fmt.Errorf("has a message with more than %d files", maxOf)
		}
		for i := range m.Files {
			m.Files[i] = said(m.Files[i], maxFact)
		}
	}
	return nil
}
