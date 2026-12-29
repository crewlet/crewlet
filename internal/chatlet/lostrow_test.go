package chatlet_test

import (
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// lostRows is what each record of a room does where something before it was lost.
func lostRows() []statelogtest.Lost {
	const named, direct, post = "channelname/create", "channel/create", "message/post"
	room := []string{named, direct}
	other := "it changes its own part, and the rest of the room is as the rows have it"
	gone := "the message isn't there, which a prune or an erase brings about any day"
	return append([]statelogtest.Lost{
		{Record: named, Answer: statelogtest.NeedsNothing},
		{Record: direct, Answer: statelogtest.NeedsNothing},
		{Record: "channel/patch", Without: room, Answer: statelogtest.LeftOut},
		{Record: "channel/retention", Without: room, Answer: statelogtest.LeftOut},
		{Record: "channel/members", Without: room, Answer: statelogtest.LeftOut},
		{Record: "channel/retention", Without: []string{"channel/patch"}, Answer: statelogtest.Applies, Why: other},
		{Record: "channel/members", Without: []string{"channel/patch", "channel/retention"}, Answer: statelogtest.Applies, Why: other},
		{Record: post, Without: []string{"channel/patch", "channel/retention", "channel/members"},
			Answer: statelogtest.Applies, Why: other},
		{Record: post, Without: room, Answer: statelogtest.LeftOut},
		{Record: post, Without: []string{post}, Answer: statelogtest.Applies,
			Why: "it takes the room's next number, as every node does from the same rows"},
		{Record: "message/edit", Without: []string{post}, Answer: statelogtest.Applies, Why: gone},
		{Record: "message/delete", Without: []string{post, "message/edit"}, Answer: statelogtest.Applies, Why: gone},
		{Record: "message/react", Without: []string{post, "message/edit"}, Answer: statelogtest.Applies, Why: gone},
		{Record: "message/take", Without: []string{post}, Answer: statelogtest.Applies, Why: gone},
		{Record: "channel/erase", Without: []string{post, "message/edit", "message/react", "message/delete"},
			Answer: statelogtest.Applies, Why: "the marker is written all the same, and it keeps the message out"},
		{Record: "channel/prune", Without: []string{post, "message/take", "channel/erase"}, Answer: statelogtest.Applies,
			Why: "it deletes what is there"},
	}, statelogtest.LostFramework()...)
}

// lostHistory is a record of every operation this log has, each about what the ones before it made.
func lostHistory() ([][]byte, error) {
	const room, talk = "room-named", "room-direct"
	const first, reply, second, inTalk = "message-1", "message-2", "message-3", "message-4"
	days, subject := 30, chatlet.ScopeSet{Subject: true}
	var records []chatlet.MutationRecord
	about := func(at chatlet.Subject, op chatlet.OpKind, payload any) {
		records = append(records, applyRecord(at, op, fmt.Sprintf("op-lost-%d", len(records)), payload, subject))
	}
	ada := chatlet.Member{Handle: "ada"}
	records = append(records, applyCreateRoom(room, "general", ada))
	about(chatlet.ChannelSubject(talk), chatlet.OpCreate, chatlet.ChannelCreate{V: chatlet.DocumentVersion, ChannelID: talk,
		Kind: chatlet.KindDM, Members: []chatlet.Member{ada, {Handle: "bo"}}, CreatedBy: "ada",
		CreatedByKind: chatlet.AuthorHuman})
	about(chatlet.ChannelSubject(room), chatlet.OpPatch, chatlet.ChannelPatch{V: chatlet.DocumentVersion, Topic: new("news")})
	about(chatlet.ChannelSubject(room), chatlet.OpRetention, chatlet.RetentionSet{V: chatlet.DocumentVersion, RetentionDays: &days})
	about(chatlet.ChannelSubject(room), chatlet.OpMembers, chatlet.MemberSet{V: chatlet.DocumentVersion,
		Members: []chatlet.Member{ada, {Handle: "cy"}}})
	records = append(records, applyPostRecord(talk, inTalk, "hello", ""),
		routedTo(applyPostRecord(room, first, "who is on this?", "", "cy"), "cy"),
		applyPostRecord(room, reply, "I am", first), applyPostRecord(room, second, "and me", ""))
	about(chatlet.MessageSubject(room), chatlet.OpTake, chatlet.ReceiptTake{V: chatlet.DocumentVersion, MessageID: first,
		Handle: "cy", As: chatlet.TakenJoined})
	about(chatlet.MessageSubject(room), chatlet.OpEdit, chatlet.MessageEdit{V: chatlet.DocumentVersion, MessageID: second,
		Body: "not me", EditedBy: "ada", EditedByKind: chatlet.AuthorHuman})
	about(chatlet.MessageSubject(room), chatlet.OpReact, chatlet.Reaction{V: chatlet.DocumentVersion, MessageID: second,
		Emoji: "+1", By: "ada", Cap: chatlet.MaxReactionEmoji})
	about(chatlet.MessageSubject(room), chatlet.OpDelete, chatlet.MessageDelete{V: chatlet.DocumentVersion, MessageID: second,
		DeletedBy: "ada", DeletedByKind: chatlet.AuthorHuman})
	about(chatlet.ChannelSubject(room), chatlet.OpErase, chatlet.MessageErase{V: chatlet.DocumentVersion,
		MessageIDs: []string{second}, By: "ada", ByKind: chatlet.AuthorHuman})
	about(chatlet.ChannelSubject(room), chatlet.OpPrune, chatlet.Prune{V: chatlet.DocumentVersion,
		Cutoff: applyBrokerAt.Add(100 * 365 * 24 * time.Hour)})
	return statelogtest.EncodedHistory(records, chatlet.Encode, encodeSuiteRecord, chatlet.KindEviction, chatlet.KindGeneration,
		chatlet.KindBarrier, chatlet.KindTrimmed)
}
