-- schema.sql — the whole database.
--
-- This file is embedded into the binary and executed in full at every boot.
-- Every statement is IF NOT EXISTS, so re-running it is a no-op. There is no
-- migration framework: adding a table is free, but adding a COLUMN to a table
-- that already exists is a silent no-op against a live database. If you add a
-- column you must either ALTER it by hand on the server or re-seed from empty.
--
-- Timestamps are fixed-width UTC text, '2006-01-02T15:04:05.000Z'. The width
-- is the point: lexicographic order is chronological order, so every range
-- query and every ORDER BY is a plain string comparison. Dates that are dates
-- rather than instants ('target_on') are '2006-01-02'.

-- The club. Members sign themselves up with a name, a password of their own
-- choosing, and the club's invite code. There is no seeded roster and no
-- administrator.
--
-- name is UNIQUE COLLATE NOCASE, so "Leo" and "leo" cannot both exist. Logins
-- look names up case-insensitively, and without this the two would be separate
-- accounts that look identical in every list.
--
-- active is the whole answer to "somebody signed up twice by mistake" and to
-- "somebody has left the club". It matters more than it looks: the vault opens
-- when EVERY member is done with a book, so one dead account would otherwise
-- block every discussion the club ever has again. A member deactivates their
-- own account; nothing else can, because there is no admin.
CREATE TABLE IF NOT EXISTS members (
    id            INTEGER PRIMARY KEY,
    name          TEXT    NOT NULL UNIQUE COLLATE NOCASE,
    password_hash TEXT    NOT NULL,
    seq           INTEGER NOT NULL,
    active        INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    created_at    TEXT    NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_members_active ON members(active);

-- The catalogue: Penguin's 100, seeded from the embedded books.json into an
-- empty table only.
--
-- rank is Penguin's reader-voted position and is the whole basis of the
-- ours-vs-theirs comparison, so it is data, not presentation order.
--
-- year is the year of first publication and is negative for BC (The Iliad,
-- The Art of War). Formatting that is Go's problem, not SQL's.
--
-- pages is a reference count for one representative edition. It is used ONLY
-- for the club projection, never for any individual's progress — for that,
-- shelf.edition_pages is the authority, because editions disagree wildly.
CREATE TABLE IF NOT EXISTS books (
    id     INTEGER PRIMARY KEY,
    rank   INTEGER NOT NULL UNIQUE,
    title  TEXT    NOT NULL,
    author TEXT    NOT NULL,
    year   INTEGER NOT NULL,
    pages  INTEGER NOT NULL CHECK (pages > 0)
);

-- One row per member per book they have engaged with at all. No row means
-- unread; there are deliberately no 100 x 6 placeholder rows.
--
-- 'abandoned' exists for exactly one reason: the vault unlocks when every
-- member is finished OR abandoned. Without it, one person giving up on
-- Ulysses would seal that discussion forever.
--
-- edition_pages is the length of THIS member's copy. It is how a page number
-- becomes a position both the pace chart and the marginalia can compare
-- across six different editions.
-- unit is how THIS member counts their way through THIS book: 'pages' for a
-- physical copy, 'percent' for a Kindle, 'chapters' for an audiobook, where
-- chapter numbers are the only position the listener is ever given.
--
-- None of them is a special case in the arithmetic. Everything downstream
-- already works in fractions of the way through — that is what makes one
-- person's note land in another person's page numbers — so each of these is
-- simply somebody whose edition is a particular number of "pages" long: 100 for
-- a percent reader, and however many chapters the recording has for a listener.
-- Set edition_pages accordingly and every computation is correct without
-- knowing anything about it.
--
-- So the column decides what gets PRINTED — "47%" or "chapter 12 of 61" rather
-- than "p.47" — and, for 'chapters' only, one conversion on the way in.
-- Reporting chapter n means "I have finished n-1 and am now in n", so the
-- position stored is n-1: see ShelfEntry.Position in store.go, which is the
-- only place in the application that knows.
--
-- 'chapters' needs edition_pages, and unlike a page count it cannot be guessed:
-- falling back to the catalogue's length would read "chapter 12 of 480".
--
-- Validation lives in Go rather than a CHECK here, so that a database migrated
-- with ALTER TABLE has exactly the same shape as a fresh one.
CREATE TABLE IF NOT EXISTS shelf (
    member_id     INTEGER NOT NULL REFERENCES members(id),
    book_id       INTEGER NOT NULL REFERENCES books(id),
    state         TEXT    NOT NULL CHECK (state IN ('reading', 'finished', 'abandoned')),
    edition_pages INTEGER          CHECK (edition_pages IS NULL OR edition_pages > 0),
    unit          TEXT    NOT NULL DEFAULT 'pages',
    started_at    TEXT    NOT NULL,
    finished_at   TEXT,
    PRIMARY KEY (member_id, book_id)
);

CREATE INDEX IF NOT EXISTS idx_shelf_book ON shelf(book_id, state);

-- Append-only page readings. The series is what the pace chart draws, so an
-- update-in-place would flatten every line to a single point. The newest row
-- for a (member, book) is that member's current position, which is what gates
-- the marginalia reveal.
CREATE TABLE IF NOT EXISTS progress (
    id        INTEGER PRIMARY KEY,
    member_id INTEGER NOT NULL REFERENCES members(id),
    book_id   INTEGER NOT NULL REFERENCES books(id),
    page      INTEGER NOT NULL CHECK (page >= 0),
    at        TEXT    NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_progress_latest ON progress(member_id, book_id, at DESC);

-- Append-only log of every pairwise comparison anybody has ever made.
--
-- This is not what the rankings are computed from -- see rankings below -- it
-- is the audit trail and the in-progress state of an insertion. Because every
-- comparison against a known order is recorded, a half-finished insertion can
-- be reconstructed from this table alone, which is why the duel loop needs no
-- session state and survives a reload.
CREATE TABLE IF NOT EXISTS votes (
    id        INTEGER PRIMARY KEY,
    voter_id  INTEGER NOT NULL REFERENCES members(id),
    winner_id INTEGER NOT NULL REFERENCES books(id),
    loser_id  INTEGER NOT NULL REFERENCES books(id),
    at        TEXT    NOT NULL,
    CHECK (winner_id <> loser_id)
);

CREATE INDEX IF NOT EXISTS idx_votes_voter ON votes(voter_id, at);

-- A member's live ranked list. position is 1-based and contiguous.
--
-- This is stored rather than derived from votes, and that is the central
-- design decision of the app. Deriving an order from sparse pairwise data
-- (Elo, Bradley-Terry) makes the result feel arbitrary: a book that just beat
-- your favourite still lands mid-table, and a duel you cast specifically to
-- swap two books may not swap them. Here the list IS the artifact, built by
-- binary insertion and edited by targeted duels, and every edit moves exactly
-- what the member expected it to move.
--
-- The unique index on (member_id, position) is real protection and is
-- affordable because every write rewrites that member's whole list inside one
-- transaction -- at most 100 rows. Do not "optimise" that into an incremental
-- UPDATE ... SET position = position + 1: SQLite does not guarantee update
-- order, so the intermediate states collide with this index.
CREATE TABLE IF NOT EXISTS rankings (
    member_id INTEGER NOT NULL REFERENCES members(id),
    book_id   INTEGER NOT NULL REFERENCES books(id),
    position  INTEGER NOT NULL CHECK (position > 0),
    PRIMARY KEY (member_id, book_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_rankings_pos ON rankings(member_id, position);

-- Both kinds of writing, in one table, because "my notes on this book" wants
-- to show them together.
--
--   'verdict' — the sealed take. anchor_pct IS NULL. At most one per member
--               per book, enforced by the partial unique index below.
--               Invisible to everybody else until the book unlocks.
--   'margin'  — a marginal note anchored at a position in the text.
--               anchor_pct is 0-100, computed from the AUTHOR's edition, and
--               redisplayed in each reader's own page numbers. Visible to a
--               reader once they pass that position.
--
-- anchor_pct is a fraction of the way through rather than a page number
-- because six editions have six different page counts and a page number is
-- meaningless across them.
CREATE TABLE IF NOT EXISTS notes (
    id         INTEGER PRIMARY KEY,
    member_id  INTEGER NOT NULL REFERENCES members(id),
    book_id    INTEGER NOT NULL REFERENCES books(id),
    kind       TEXT    NOT NULL CHECK (kind IN ('verdict', 'margin')),
    anchor_pct REAL             CHECK (anchor_pct IS NULL OR (anchor_pct >= 0 AND anchor_pct <= 100)),
    body       TEXT    NOT NULL,
    at         TEXT    NOT NULL,
    CHECK ((kind = 'verdict' AND anchor_pct IS NULL)
        OR (kind = 'margin'  AND anchor_pct IS NOT NULL))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_notes_one_verdict
    ON notes(member_id, book_id) WHERE kind = 'verdict';

CREATE INDEX IF NOT EXISTS idx_notes_book ON notes(book_id, kind, anchor_pct);

-- Books whose vault has opened, and when.
--
-- This is the one derived fact in the database that is deliberately frozen
-- rather than recomputed, and the reason is new members.
--
-- The live condition is "every active member has finished or abandoned it". A
-- member joining later increases the denominator, so a book that had already
-- opened — whose verdicts everybody has read, and probably already argued
-- about over dinner — would silently re-seal. That is not a discussion the app
-- gets to reopen.
--
-- The row is written at the moment the last member finishes, inside SetState,
-- not when somebody happens to look at the page. Otherwise a member joining in
-- between the last finish and the first page view would still re-seal it.
CREATE TABLE IF NOT EXISTS unlocks (
    book_id INTEGER PRIMARY KEY REFERENCES books(id),
    at      TEXT NOT NULL
);

-- What the club has agreed to read, and roughly by when. This is the one
-- thing in the schema that is a decision rather than a record: it cannot be
-- derived from anybody's shelf, because "we are all reading Dracula, aim for
-- the end of March" is a conversation that happened elsewhere.
--
-- target_on is soft. Nothing enforces it, nothing nags. It exists so the
-- round page can say "eleven days past target" and let social pressure do the
-- rest.
CREATE TABLE IF NOT EXISTS rounds (
    id         INTEGER PRIMARY KEY,
    book_id    INTEGER NOT NULL REFERENCES books(id),
    target_on  TEXT    NOT NULL,
    created_at TEXT    NOT NULL,
    closed_at  TEXT
);

CREATE INDEX IF NOT EXISTS idx_rounds_open ON rounds(created_at DESC) WHERE closed_at IS NULL;
