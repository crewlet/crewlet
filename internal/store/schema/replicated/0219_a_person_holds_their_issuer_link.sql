-- A person's link to the OpenID Connect issuer their node signs people in through (ADR-0185): the
-- keyed blind of the issuer and the subject it names them by (internal/iamdomain's
-- Blinder.IssuerSubject), empty for a person with no link. Never the subject itself.
--
-- A DIRECTORY VALUE, beside the login and the address: one holder each, decided free on the
-- directory's subject and never by a constraint (internal/iamdomain's package doc), so it is a
-- column on the row, written by an enrolment that redeems an invitation through the issuer and by
-- a link record, and gone with the row on a removal.
--
-- WHO HAS TO AGREE ON IT: every data node, derived from the identity log by its one applier. The
-- default is every row's value before this file: no record set a link before the column existed.
ALTER TABLE iam_people ADD COLUMN issuer_blind TEXT NOT NULL DEFAULT '';
CREATE INDEX iam_people_issuer_idx ON iam_people (issuer_blind);                            -- an issuer's subject to the person linked to it
