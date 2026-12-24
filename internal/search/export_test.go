package search

import "time"

// The index's statements, for its plan gate: it explains the statement the
// indexer issues rather than a copy that can drift from it.
const (
	LexicalLookUpStatement        = lexicalLookUpStatement
	LexicalLengthStatement        = lexicalLengthStatement
	LexicalClearPostingsStatement = lexicalClearPostingsStatement
	LexicalMoveTermsStatement     = lexicalMoveTermsStatement
	LexicalWritePostingsStatement = lexicalWritePostingsStatement
	LexicalRemoveDocStatement     = lexicalRemoveDocStatement
	LexicalOrphanWalkStatement    = lexicalOrphanWalkStatement
	LexicalIndexedCountStatement  = lexicalIndexedCountStatement
	LinkedFromStatement           = linkedFromStatement
)

// The lexical index's statement builders, on the same terms.
var (
	LexicalPostingScanStatement = lexicalPostingScanStatement
	LexicalTermDocsStatement    = lexicalTermDocsStatement
	LexicalForgetTermsStatement = lexicalForgetTermsStatement
	LexicalHeldStatement        = lexicalHeldStatement
)

// SetClock times f's passes by now, for the cases that let a pass lapse.
func SetClock(f *FanOut, now func() time.Time) { f.now = now }

// PassOverFor is [passOverFor].
const PassOverFor = passOverFor

// The chat index's statements, for its plan gate: it explains what the index
// issues rather than copies that can drift from it.
var (
	ChatChangedReachStatement     = chatChangedReachStatement
	ChatChangedRowsStatement      = chatChangedRowsStatement
	ChatErasedReachStatement      = chatErasedReachStatement
	ChatErasedRowsStatement       = chatErasedRowsStatement
	ChatPastWatermarkStatement    = chatPastWatermarkStatement
	ChatPastErasedStatement       = chatPastErasedStatement
	ChatLiveOldestStatement       = chatLiveOldestStatement
	ChatHeldOldestStatement       = chatHeldOldestStatement
	ChatRoomRotationStatement     = chatRoomRotationStatement
	ChatHeldDocStatement          = chatHeldDocStatement
	ChatPrunedDocsStatement       = chatPrunedDocsStatement
	ChatDropBatchStatement        = chatDropBatchStatement
	ChatClearPostingsStatement    = chatClearPostingsStatement
	ChatRemoveDocStatement        = chatRemoveDocStatement
	ChatDocInsertStatement        = chatDocInsertStatement
	ChatDocRewriteStatement       = chatDocRewriteStatement
	ChatLastDocStatement          = chatLastDocStatement
	ChatRoomNumberStatement       = chatRoomNumberStatement
	ChatMoveRoomStatement         = chatMoveRoomStatement
	ChatForgetRoomStatement       = chatForgetRoomStatement
	ChatSpeakerNumberStatement    = chatSpeakerNumberStatement
	ChatForgetWriterStatement     = chatForgetWriterStatement
	ChatForgetSpeakerStatement    = chatForgetSpeakerStatement
	ChatForgetTermsStatement      = chatForgetTermsStatement
	ChatWatermarkStatement        = chatWatermarkStatement
	ChatErasedThroughStatement    = chatErasedThroughStatement
	ChatAdvanceWatermarkStatement = chatAdvanceWatermarkStatement
	ChatAdvanceErasedStatement    = chatAdvanceErasedStatement
	ChatBeginRebuildStatement     = chatBeginRebuildStatement
	ChatStateStatement            = chatStateStatement
	ChatRecordInstanceStatement   = chatRecordInstanceStatement
	ChatRebuiltStatement          = chatRebuiltStatement
	ChatCorpusStatement           = chatCorpusStatement
	ChatRebuiltDrops              = chatRebuiltDrops
	ChatRoomsStatement            = chatRoomsStatement
	ChatSpeakerStatement          = chatSpeakerStatement
	ChatTermStatement             = chatTermStatement
	ChatBeforeStatement           = chatBeforeStatement
	ChatStretchStatement          = chatStretchStatement
	ChatLookUpStatement           = chatLookUpStatement
	ChatNewestStatement           = chatNewestStatement
	ChatSinceStatement            = chatSinceStatement
	ChatIDsStatement              = chatIDsStatement
	ChatHydrateStatement          = chatHydrateStatement
)

// SetChatScan bounds what reading a word may cost a search of x, for the cases that reach the bound
// with a small corpus.
func SetChatScan(x *ChatIndexer, n int64) { x.scan = n }

// ChatWholeWords is how many words of a search may each be read as far as that, and ChatSearchWords
// how many of a question's it looks for.
const (
	ChatWholeWords  = chatWholeWords
	ChatSearchWords = chatSearchWords
)

// The change index's statements and builders, for its plan gate.
var (
	ChangeStateStatement         = changeStateStatement
	ChangeAdvanceStatement       = changeAdvanceStatement
	ChangeSeenStatement          = changeSeenStatement
	ChangeRestartStatement       = changeRestartStatement
	ChangeHeldDocStatement       = changeHeldDocStatement
	ChangeHeldInRangeStatement   = changeHeldInRangeStatement
	ChangeDocInsertStatement     = changeDocInsertStatement
	ChangeDocRewriteStatement    = changeDocRewriteStatement
	ChangeDocScopeStatement      = changeDocScopeStatement
	ChangeRemoveDocStatement     = changeRemoveDocStatement
	ChangeClearPostingsStatement = changeClearPostingsStatement
	ChangeNextRepoStatement      = changeNextRepoStatement
	ChangeRepoDocsStatement      = changeRepoDocsStatement
	ChangeTermCountStatement     = changeTermCountStatement
	ChangeTermFloorStatement     = changeTermFloorStatement
	ChangeScopeCountStatement    = changeScopeCountStatement
	ChangeScopeFloorStatement    = changeScopeFloorStatement
	ChangeHeldByTermStatement    = changeHeldByTermStatement
	ChangeHeldByScopeStatement   = changeHeldByScopeStatement
	ChangeScopes                 = changeScopes
	ChangePostingsInsert         = changePostingsInsert
	ChangeBackStatement          = changeBackStatement
	ChangeDocKeysStatement       = changeDocKeysStatement
	ChangeDocArenaTopStatement   = changeDocArenaTopStatement
	NextChangeBatch              = nextChangeBatch
)

// SetChangeBatchCap bounds the description bytes x's walk batches take, and starts its budget there,
// for the cases that cut batches with a small corpus.
func SetChangeBatchCap(x *ChangeIndexer, n int) {
	x.forward.n, x.forward.most, x.back.n, x.back.most = n, n, n, n
}

// SetChangeWriteTimer makes took how long x judges each of its writes to have taken.
func SetChangeWriteTimer(x *ChangeIndexer, took func(time.Time) time.Duration) { x.since = took }

// ChangeBatchBudgets is x's next forward batch, backward batch and drop step.
func ChangeBatchBudgets(x *ChangeIndexer) (forward, back, drop int) {
	return x.forward.n, x.back.n, x.drop.n
}

// SetChangeTextScan bounds what one search of x reads of what it drives on, for the cases that
// reach the bound with a small corpus.
func SetChangeTextScan(x *ChangeIndexer, n int) { x.scan = n }
