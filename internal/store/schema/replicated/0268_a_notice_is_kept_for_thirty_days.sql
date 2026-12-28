-- An automatic reply and a mail server's notice of failure go after thirty days, as every
-- email does that reached nobody (internal/emaildomain, Log.Over).
--
-- The others of those are found by their state (email_messages_state_idx). These two stand
-- closed, as an email does that its agent has dealt with and that stays for a year. A
-- stranger causes a thousand a day, and the question for those that are over comes every hour,
-- so they have an index of their own, which holds nothing else.
CREATE INDEX email_messages_notice_idx ON email_messages (at, id)
    WHERE state = 'closed' AND kind IN ('automatic', 'returned');    -- deletions by age of what reached nobody
