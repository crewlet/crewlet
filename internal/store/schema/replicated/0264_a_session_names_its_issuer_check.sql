-- The sign-in a session's issuer is asked about, when an OpenID Connect issuer's sign-in opened it
-- (ADR-0185): the id internal/coord files what the issuer is asked with under, empty for every
-- other session. A session that replaces another keeps it, so one sign-in is asked about once.
--
-- WHO HAS TO AGREE ON IT: every data node, derived from the identity log by its one applier from
-- the session's start record. The default is every row's value before this file: no record set
-- one before the column existed.
ALTER TABLE iam_sessions ADD COLUMN issuer_check TEXT NOT NULL DEFAULT '';
CREATE INDEX iam_sessions_issuer_check_idx ON iam_sessions (issuer_check);  -- every session an issuer is asked about, and one sign-in's
