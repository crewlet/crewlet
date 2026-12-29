package module_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// Passages of the made-up chat that the cases take out or replace.
const (
	directChat  = "      chat: {channel: channel, message: message, thread: thread, direct: true}\n"
	channelChat = "      chat: {channel: channel, message: message, thread: thread}\n"
	directTo    = "      for: {account: to, waits: true, because: It is a direct message}\n"
	named       = `        - {account: "named[]", waits: true, because: You were named}` + "\n"
	followed    = "        - {followers: true, because: You are in this thread}\n"
	raise       = `        json: {channel: "{args.channel}", thread: "{args.thread}", says: "{args.text}"}` + "\n"
	raised      = "      set:\n        post: https://api.lounge.example.com/working\n" + raise
	lower       = `        json: {channel: "{args.channel}", thread: "{args.thread}"}` + "\n"
	lowered     = "      clear:\n        post: https://api.lounge.example.com/idle\n" + lower
	readsThread = "    thread: {by: program}\n"
)

// lounge is the made-up chat with each pair's second text in the place of its first.
func lounge(t *testing.T, pairs ...string) []byte {
	t.Helper()
	file := moduletest.Lounge
	for pair := range slices.Chunk(pairs, 2) {
		if n := strings.Count(file, pair[0]); n != 1 {
			t.Fatalf("this stands in the definition %d times, and a case replaces one place:\n%s", n, pair[0])
		}
		file = strings.Replace(file, pair[0], pair[1], 1)
	}
	return []byte(file)
}

// loungeJobs is the part of it that says what the engine has the app do.
func loungeJobs() string { return moduletest.Lounge[strings.Index(moduletest.Lounge, "\njobs:\n"):] }

// A CHAT IS READ AS ITS FILE SAYS: what its app shows while an agent works, whether the
// program reads a thread, and where each event's message stands.
func TestAChatIsReadAsItsFileSays(t *testing.T) {
	t.Parallel()
	d, err := module.Parse(lounge(t))
	if err != nil {
		t.Fatal(err)
	}
	c := d.Jobs.Chat
	if c == nil || c.Status == nil || c.Status.Clear == nil || !c.Thread {
		t.Fatalf("the chat is %+v", c)
	}
	s := c.Status
	if set, clear := s.Set.URL.String(), s.Clear.URL.String(); s.Every != 45*time.Second || !s.Words() ||
		set != "https://api.lounge.example.com/working" || clear != "https://api.lounge.example.com/idle" {
		t.Errorf("each %s it asks %s, with words %v, and at the end %s", s.Every, set, s.Words(), clear)
	}
	for i, direct := range []bool{true, false} {
		p := d.Webhook.Events[i].Chat
		if p == nil || p.Channel.String() != "channel" || p.Message.String() != "message" || p.Thread.String() != "thread" || p.Direct != direct {
			t.Errorf("message %d stands at %+v, want direct %v", i, p, direct)
		}
		if e := d.Webhook.Events[i]; !e.About.IsZero() || e.Writer.String() != "from" {
			t.Errorf("message %d is about %s, which its place says, and by %s, where who sent it wrote it", i, e.About, e.Writer)
		}
	}

	const word = `, says: "{args.text}"`
	for name, c := range map[string]struct {
		file                         []byte
		status, words, clear, thread bool
	}{
		"the job alone":              {lounge(t, loungeJobs(), "\njobs: {chat: {}}\n"), false, false, false, false},
		"a mark without words":       {lounge(t, word, ""), true, false, true, true},
		"one that ends by itself":    {lounge(t, lowered, ""), true, true, false, true},
		"one that nobody reads for":  {lounge(t, readsThread, ""), true, true, true, false},
		"a thread and nothing shown": {lounge(t, loungeJobs(), "\njobs:\n  chat:\n"+readsThread), false, false, false, true},
	} {
		d, err := module.Parse(c.file)
		if err != nil {
			t.Errorf("%s: it is refused:\n%v", name, err)
			continue
		}
		got := d.Jobs.Chat
		if got == nil {
			t.Errorf("%s: it is no chat", name)
			continue
		}
		status := got.Status != nil
		if status != c.status || got.Thread != c.thread || status && (got.Status.Words() != c.words || (got.Status.Clear != nil) != c.clear) {
			t.Errorf("%s: it reads as %+v with %+v", name, got, got.Status)
		}
	}
}

// TestAWrongChatIsRefusedWithItsLine names, for each rule about the job, one file that
// breaks it.
func TestAWrongChatIsRefusedWithItsLine(t *testing.T) {
	t.Parallel()
	const noThread = "is about a thread, and no event says which one its message is in"
	flat := []string{directChat, strings.Replace(directChat, ", thread: thread", "", 1), channelChat, strings.Replace(channelChat, ", thread: thread", "", 1)}
	about := []string{directChat, "      about: thread\n", channelChat, "      about: thread\n"}
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"a message of no chat":      {[]string{loungeJobs(), "\n"}, "webhook.events[0].chat says where a message stands in the company's chat, and the module is none"},
		"a chat without a message":  {about, "jobs.chat is the company's chat, and no event is a message there"},
		"what it belongs to, twice": {[]string{directChat, directChat + "      about: thread\n"}, "webhook.events[0] has an about beside its chat"},
		"facts beside its words":    {[]string{directChat, directChat + "      facts: {Room: channel}\n"}, "webhook.events[0] has facts beside its chat"},
		"a commit beside its words": {[]string{directChat, directChat + "      commit: message\n"}, "webhook.events[0] has a commit"},
		"a comment beside its chat": {[]string{directChat, directChat + "      comment: true\n"}, "is a comment: leave out chat"},
		"a message of no channel":   {[]string{directChat, strings.Replace(directChat, "channel: channel, ", "", 1)}, `webhook.events[0].chat needs "channel"`},
		"a message without an id":   {[]string{directChat, strings.Replace(directChat, "message: message, ", "", 1)}, `webhook.events[0].chat needs "message"`},
		"a message to nobody":       {[]string{directTo, ""}, `webhook.events[0] needs "for"`},
		"a message by nobody":       {[]string{directTo + "      by: from\n", directTo}, `webhook.events[0] needs "by"`},
		"direct in a word":          {[]string{"thread: thread, direct: true", "thread: thread, direct: im"}, "chat.direct must be true or false"},
		"a place it has not":        {[]string{directChat, strings.Replace(directChat, "direct:", "room: channel, direct:", 1)}, "chat.room is not a key of the format here"},
		"no saying how often":       {[]string{"      every: 45s\n", ""}, `jobs.chat.status needs "every"`},
		"all the time":              {[]string{"every: 45s", "every: 2s"}, "status.every must be between 3s and 5m0s"},
		"hardly ever":               {[]string{"every: 45s", "every: 6m"}, "status.every must be between 3s and 5m0s"},
		"nothing that shows it":     {[]string{raised, ""}, `jobs.chat.status needs "set"`},
		"words to end with":         {[]string{lower, strings.Replace(lower, `"}`, `", says: "{args.text}"}`, 1)}, "names {args.text}, which nothing here fills"},
		"a place nothing fills":     {[]string{raise, strings.Replace(raise, "args.text", "args.words", 1)}, "names {args.words}, which nothing here fills"},
		"a thread read by hand":     {[]string{readsThread, "    thread: {by: hand}\n"}, `chat.thread.by is "hand": choose "program"`},
		"a thread read by nobody":   {[]string{readsThread, "    thread: {}\n"}, `chat.thread needs "by"`},
		"a thread and no program":   {[]string{"program:\n  protocol: 1\n\n", ""}, "jobs.chat.thread is done by the module's program, and the file has none"},
		"nobody knows whose words": {[]string{"  check: {by: program}\n", "", named, "", followed + "      by: from\n", followed + "      by: nobody\n",
			directTo + "      by: from\n", "      for: {followers: true, because: You are in it}\n      by: nobody\n"},
			"jobs.chat.thread names an account, and nothing says which one is an agent's"},
		"a thread no message is in":   {flat, "jobs.chat.thread " + noThread},
		"a mark in such a thread":     {flat, "jobs.chat.status.set " + noThread},
		"its end in such a thread":    {flat, "jobs.chat.status.clear " + noThread},
		"a chat of another key":       {[]string{readsThread, readsThread + "    typing: always\n"}, "jobs.chat.typing is not a key of the format here"},
		"a status asked of a program": {[]string{raised, "      by: program\n"}, "status.by is not a key of the format here"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := module.Parse(lounge(t, c.replace...))
			if err == nil {
				t.Fatal("it was taken")
			}
			if !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "line ") {
				t.Errorf("the refusal is\n%v\nwant %q with its line", err, c.want)
			}
		})
	}
}

// AN APP WITHOUT THREADS IS A CHAT ALL THE SAME: its file names no thread anywhere, and
// nothing in it is about one.
func TestAChatWithoutThreadsSaysNothingOfThem(t *testing.T) {
	t.Parallel()
	const inThread = `, thread: "{args.thread}"`
	file := strings.NewReplacer(", thread: thread", "", inThread, "", readsThread, "").Replace(moduletest.Lounge)
	d, err := module.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	if c := d.Jobs.Chat; c == nil || c.Thread || c.Status == nil || !d.Webhook.Events[1].Chat.Thread.IsZero() {
		t.Errorf("it is read as %+v", c)
	}
}
