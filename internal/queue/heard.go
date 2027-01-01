package queue

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/queue/topics"
)

// HeardOn is the subjects a mailbox's broker says on that it stored a letter:
// the topic's, and its lane's where it has one ([topics.HeardPrefix]).
func HeardOn(topic string) ([]string, error) {
	if !topics.IsMailbox(topic) {
		return nil, fmt.Errorf("queue: %s is a log, which a broadcast subscription reads: only a "+
			"mailbox's letters are heard of", topic)
	}
	if err := LiteralSubject(topic); err != nil {
		return nil, err
	}
	on := []string{topics.HeardPrefix + topic}
	if HasLane(topic) {
		on = append(on, topics.HeardPrefix+LaneOf(topic))
	}
	return on, nil
}
