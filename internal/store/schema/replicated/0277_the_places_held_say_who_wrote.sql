-- The places held for answers are counted by who wrote the email as well: outsiders may use a
-- part of what may be sent, whether an agent has answered them or not (internal/email/book,
-- the table of shares). `who` joins the index that they are counted from, or every count would
-- read each of those emails for it, and one is made for most emails that come.
DROP INDEX email_messages_held_idx;
CREATE INDEX email_messages_held_idx ON email_messages (agent_key, new, who) WHERE answer_by != 0;    -- the places held, by agent and by who wrote
