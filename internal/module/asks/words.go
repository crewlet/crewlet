package asks

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Line is one kind of thing a module asks for, whose sentence the command and the
// dashboard say in the same words.
type Line string

// The kinds, each spelt as the dashboard's own copy has it.
const (
	LineHosts      Line = "hosts"
	LineLinks      Line = "links"
	LineProgram    Line = "program"
	LineAccounts   Line = "accounts"
	LineChosen     Line = "accounts_chosen"
	LineAsCompany  Line = "as_company"
	LineBox        Line = "box"
	LineGit        Line = "git"
	LineEnds       Line = "ends"
	LineRuns       Line = "runs"
	LineTexts      Line = "texts"
	LineTrips      Line = "trips"
	LineSignIn     Line = "sign_in"
	LineMaySignIn  Line = "sign_in_optional"
	LineSpend      Line = "spend"
	LineAtlas      Line = "atlas"
	LineChat       Line = "chat"
	LineChatThread Line = "chat_thread"
	LineCodeHost   Line = "code_host"
	LineTracker    Line = "tracker"
	LineKnowledge  Line = "knowledge"
)

// lines are the sentences, {app} standing for what people call the app and {token} for what
// an agent signs in with there. SOMEBODY SAYS YES TO THEM, so each says what the module can do
// and to what, in no word of Crewlet's own that a newcomer hasn't met. The dashboard's copy is
// ASK_LINES, held to this one by TestTheDashboardAsksInTheSameWords.
var lines = map[Line]string{
	LineHosts:      "Sends requests to",
	LineLinks:      "Shows links to",
	LineProgram:    "Runs a program beside Crewlet, which can't read your files or secrets",
	LineAccounts:   "Makes an account at {app} for each agent you turn on",
	LineChosen:     "Makes an account at {app} for each agent you give one of its own",
	LineAsCompany:  "Has agents work at {app} with your company's account until you give them one of their own",
	LineBox:        "Signs each agent's own commands in to {app}",
	LineGit:        "Signs each agent's git in to",
	LineEnds:       "Cancels an agent's {token} at {app} once you turn the agent off or paste another",
	LineRuns:       "Writes a script for you to run at {app}, which sets it up",
	LineTexts:      "Gives you a text to paste at {app}, which sets it up",
	LineTrips:      "Sends you to {app} to approve each agent",
	LineSignIn:     "Asks one person to sign in at {app} for the whole company",
	LineMaySignIn:  "Lets one person sign in at {app} for the whole company",
	LineSpend:      "Lets agents ask to spend money at {app}",
	LineAtlas:      "Adds what you have at {app} to the Atlas page",
	LineChat:       "Can be your company's chat",
	LineChatThread: "Reads threads for your agents",
	LineCodeHost:   "Can be where your company's code lives",
	LineTracker:    "Can be where your company's tasks are kept",
	LineKnowledge:  "Can be where your company's pages are kept",
}

// Says is the sentence of one line of what an app asks for.
func (a Asks) Says(line Line, app string) string {
	return strings.NewReplacer("{app}", app, "{token}", a.token()).Replace(lines[line])
}

// token is what an agent signs in with, by its own label where there is one of it and
// written as it stands inside a sentence: "API key", "access token".
func (a Asks) token() string {
	var own []string
	for _, s := range a.Secrets {
		if s.Agents {
			own = append(own, s.Label)
		}
	}
	if len(own) != 1 {
		return "token"
	}
	first, n := utf8.DecodeRuneInString(own[0])
	if second, _ := utf8.DecodeRuneInString(own[0][n:]); unicode.IsLower(second) {
		return string(unicode.ToLower(first)) + own[0][n:]
	}
	return own[0]
}
