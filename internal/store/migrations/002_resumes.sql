-- Resume library. Files live in Postgres so they're covered by the same backups as
-- everything else; resumes are small (typically < 500 KB).
CREATE TABLE resumes (
    id           BIGSERIAL PRIMARY KEY,
    name         TEXT        NOT NULL UNIQUE,
    notes        TEXT        NOT NULL DEFAULT '',
    filename     TEXT        NOT NULL,
    content_type TEXT        NOT NULL,
    size_bytes   INT         NOT NULL,
    data         BYTEA       NOT NULL,
    archived     BOOLEAN     NOT NULL DEFAULT false,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE applications
    ADD COLUMN resume_id BIGINT REFERENCES resumes(id) ON DELETE RESTRICT;
CREATE INDEX applications_resume_id_idx ON applications (resume_id);
