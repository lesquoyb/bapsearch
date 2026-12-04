-- A run is one unit of work streamed to clients: a search, a follow-up, an
-- advanced research. Everything that happens in it is an event.
CREATE TABLE runs (
    id         TEXT PRIMARY KEY,
    kind       TEXT NOT NULL,
    input      TEXT NOT NULL,          -- JSON of the request that started it
    status     TEXT NOT NULL,          -- running | done | failed | cancelled
    created_at INTEGER NOT NULL,       -- unix milliseconds
    updated_at INTEGER NOT NULL
);

CREATE INDEX runs_created_at ON runs (created_at);

-- Append-only journal. It feeds live clients (resume with Last-Event-ID),
-- replays past runs identically, times each step, and is the raw material
-- for training datasets.
CREATE TABLE events (
    run_id TEXT    NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    seq    INTEGER NOT NULL,
    type   TEXT    NOT NULL,
    at     INTEGER NOT NULL,           -- unix milliseconds
    data   TEXT    NOT NULL,           -- JSON
    PRIMARY KEY (run_id, seq)
) WITHOUT ROWID;
