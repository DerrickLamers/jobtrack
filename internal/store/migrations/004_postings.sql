-- Job posting captured for each application, so the description survives the employer
-- taking the posting down.
ALTER TABLE applications
    ADD COLUMN posting_url         TEXT        NOT NULL DEFAULT '',
    ADD COLUMN posting_title       TEXT        NOT NULL DEFAULT '',
    ADD COLUMN posting_text        TEXT        NOT NULL DEFAULT '',
    ADD COLUMN posting_source      TEXT        NOT NULL DEFAULT '',
    ADD COLUMN posting_captured_at TIMESTAMPTZ,
    ADD COLUMN posting_error       TEXT        NOT NULL DEFAULT '',
    ADD COLUMN posting_attempts    INT         NOT NULL DEFAULT 0;
