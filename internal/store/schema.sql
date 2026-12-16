-- A run is one unit of work streamed to clients: a search, a follow-up, an
-- advanced research. Everything that happens in it is an event.
CREATE TABLE runs (
    id         TEXT PRIMARY KEY,
    kind       TEXT NOT NULL,
    input      TEXT NOT NULL,          -- JSON of the request that started it
    status     TEXT NOT NULL,          -- running | done | failed | cancelled
    created_at INTEGER NOT NULL,       -- unix milliseconds
    updated_at INTEGER NOT NULL,
    user       TEXT NOT NULL DEFAULT '' -- who started it (the proxy's user header); '' without users
);

CREATE INDEX runs_created_at ON runs (created_at);
CREATE INDEX runs_user_created_at ON runs (user, created_at);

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

-- What the user said about a run: the answer, a source, a passage, and the
-- implicit signals (a source opened). Kept apart from the journal, which
-- closes with the run; feedback often comes after. Raw material, with the
-- journal, for the training datasets (docs/refonte.md § 10).
CREATE TABLE feedback (
    id            INTEGER PRIMARY KEY,
    run_id        TEXT    NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    at            INTEGER NOT NULL,     -- unix milliseconds
    target        TEXT    NOT NULL,     -- answer | source | passage | open
    url           TEXT    NOT NULL DEFAULT '',
    passage_index INTEGER,              -- the passage, for target = passage
    value         INTEGER NOT NULL,     -- 1 useful, -1 not useful, 0 withdrawn or a mere signal
    note          TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX feedback_run ON feedback (run_id);
