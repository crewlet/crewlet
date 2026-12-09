-- The issuer's own session a session was opened under, when an OpenID Connect issuer's sign-in
-- opened it (ADR-0185): the keyed blind of the issuer and the `sid` it names that session by
-- (internal/iamdomain's Blinder.IssuerSession), empty for every other session. Never the `sid`.
-- What the issuer's back-channel logout ends a session by.
--
-- WHO HAS TO AGREE ON IT: every data node, derived from the identity log by its one applier from
-- the session's start record. The default is every row's value before this file: no record set
-- one before the column existed.
ALTER TABLE iam_sessions ADD COLUMN issuer_session TEXT NOT NULL DEFAULT '';
CREATE INDEX iam_sessions_issuer_session_idx ON iam_sessions (issuer_session);  -- an issuer's session to the sessions opened under it
