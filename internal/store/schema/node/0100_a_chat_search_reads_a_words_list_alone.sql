-- A chat search reads a word's list, and nothing beside it.
--
-- WHO HAS TO AGREE ON IT: this node alone, as every keyword index: derived from replicated rows by its own walk.
--
-- A posting named its message and nothing else of it, so a search looked each one's message up for its room, its speaker
-- and its length, and read at most the newest 5,000 of a word's. An older message holding two common words was not
-- found, and the answer said nothing of it. The index a list is read through now holds all a search asks of a posting,
-- and what it weighs one by as the one line it reads: a hundred thousand take as long as the 5,000 did.
--
-- THE ROOM STANDS BEFORE THE MESSAGE, so a search of one room reads that room's part of a list and nothing else.
--
-- NUMBERS, where each posting held its message's id in three places: the index takes half the bytes it took. A message is
-- numbered in the order the walk first met it and keeps its number through every edit, so a list's newest are its
-- highest, and no more messages lie between two numbers than they differ by.
--
-- Built again, from the start of the forward walk, which is what an emptied index and a state row of a new one ask for.

DROP INDEX chat_postings_doc_idx;
DROP TABLE chat_postings;
DROP INDEX chat_docs_prune_idx;
DROP TABLE chat_docs;
DROP TABLE chat_index_rooms;
DROP TABLE chat_index_terms;

-- chat_docs: each message the index holds. `newest` is when the newest of this message and every one numbered before it
-- was posted, in any room: a message an edit moved in the walk's order is numbered after newer ones, and `newest` is how
-- late a search that reads from a number on has to look for the newest message of its own rooms that it did not read. It
-- is never told to anybody, for it may be when a message was posted that they cannot see.
CREATE TABLE chat_docs (
    doc        INTEGER NOT NULL PRIMARY KEY,
    id         TEXT    NOT NULL UNIQUE,
    room       INTEGER NOT NULL,
    speaker    INTEGER NOT NULL,
    length     INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    newest     INTEGER NOT NULL
);
CREATE INDEX chat_docs_prune_idx ON chat_docs (room, created_at);

-- chat_postings: `room` and `speaker` ARE THE MESSAGE'S, copied onto each of its postings, all written anew when it is
-- indexed again. `line` is what a search weighs the posting by: how often the message says the word, how many words it
-- has, its room's number and its own in one (the room's shifted 32 bits left), and the forms the word stands in. A slot is
-- the message's number shifted 16 bits left plus the word's place among its words: no foreign key, since that range is
-- the only link a message has to its postings and needs no index of its own.
CREATE TABLE chat_postings (
    slot    INTEGER NOT NULL PRIMARY KEY,
    term    TEXT    NOT NULL,
    room    INTEGER NOT NULL,
    doc     INTEGER NOT NULL,
    speaker INTEGER NOT NULL,
    line    TEXT    NOT NULL
);
CREATE INDEX chat_postings_term_idx ON chat_postings (term, room, doc, speaker, line);

-- chat_index_rooms and chat_index_speakers: the number each room and each speaker is filed under, and what a room holds.
-- A row goes with its last message, so a handle is not kept past the messages it wrote.
CREATE TABLE chat_index_rooms (
    room       INTEGER NOT NULL PRIMARY KEY,
    channel_id TEXT    NOT NULL UNIQUE,
    docs       INTEGER NOT NULL,
    tokens     INTEGER NOT NULL
);
CREATE TABLE chat_index_speakers (
    speaker INTEGER NOT NULL PRIMARY KEY,
    handle  TEXT    NOT NULL UNIQUE
);

-- chat_index_writers: how many of a room's messages a speaker wrote, and the lowest and the highest number of one they
-- have. PER ROOM, so that a search for what somebody said reads the rooms they wrote in, of those its asker may see, and
-- tells nothing of any other.
CREATE TABLE chat_index_writers (
    speaker INTEGER NOT NULL,
    room    INTEGER NOT NULL,
    docs    INTEGER NOT NULL,
    first   INTEGER NOT NULL,
    last    INTEGER NOT NULL,
    PRIMARY KEY (speaker, room)
);

-- chat_index_terms: how many of a room's messages say a word, and the lowest and the highest number of one that has said
-- it. In both, a removal leaves the numbers as they were: a search looks for nothing outside them, and further apart than
-- need be they only have it look where nothing is.
CREATE TABLE chat_index_terms (
    term  TEXT    NOT NULL,
    room  INTEGER NOT NULL,
    docs  INTEGER NOT NULL,
    first INTEGER NOT NULL,
    last  INTEGER NOT NULL,
    PRIMARY KEY (term, room)
);

UPDATE chat_index_state
   SET through_rev = 0, erased_through = 0, rebuilding = 0, built_from = '', updated_at = 0
 WHERE id = 1;
