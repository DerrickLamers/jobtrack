CREATE TABLE applications (
    id                BIGSERIAL PRIMARY KEY,
    company           TEXT        NOT NULL,
    company_key       TEXT        NOT NULL,
    role              TEXT        NOT NULL DEFAULT '',
    role_key          TEXT        NOT NULL DEFAULT '',
    status            TEXT        NOT NULL DEFAULT 'applied'
                      CHECK (status IN ('applied','interviewing','rejected','offer','withdrawn')),
    applied_at        TIMESTAMPTZ NOT NULL,
    status_updated_at TIMESTAMPTZ NOT NULL,
    source            TEXT        NOT NULL DEFAULT 'email' CHECK (source IN ('email','manual')),
    notes             TEXT        NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX applications_company_key_idx ON applications (company_key);

CREATE TABLE messages (
    id                  BIGSERIAL PRIMARY KEY,
    graph_id            TEXT        NOT NULL UNIQUE,
    internet_message_id TEXT        UNIQUE,
    received_at         TIMESTAMPTZ NOT NULL,
    from_name           TEXT        NOT NULL DEFAULT '',
    from_address        TEXT        NOT NULL DEFAULT '',
    subject             TEXT        NOT NULL DEFAULT '',
    body_preview        TEXT        NOT NULL DEFAULT '',
    body_text           TEXT        NOT NULL DEFAULT '',
    kind                TEXT        NOT NULL
                        CHECK (kind IN ('applied','rejected','interview','other')),
    company             TEXT        NOT NULL DEFAULT '',
    role                TEXT        NOT NULL DEFAULT '',
    ats                 TEXT        NOT NULL DEFAULT '',
    application_id      BIGINT      REFERENCES applications(id) ON DELETE SET NULL,
    review_state        TEXT        NOT NULL DEFAULT 'auto'
                        CHECK (review_state IN ('auto','needs_review','manual','ignored')),
    review_reason       TEXT        NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX messages_application_id_idx ON messages (application_id);
CREATE INDEX messages_review_state_idx ON messages (review_state);

-- Small key/value table: Graph delta link, refresh token, last sync info.
CREATE TABLE sync_state (
    key        TEXT PRIMARY KEY,
    value      TEXT        NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
