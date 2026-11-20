package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Every SQL statement in the application lives in this file. When something is
// wrong with what is in the database, there is exactly one place to look.

// Fixed-width UTC text. The width is load-bearing: it makes lexicographic
// order chronological, so ORDER BY at, MAX(at) and every range comparison are
// plain string operations.
const (
	tsFormat   = "2006-01-02T15:04:05.000Z"
	dateFormat = "2006-01-02"
)

var (
	ErrInvalidState    = errors.New("invalid state")
	ErrInvalidProgress = errors.New("invalid progress")
	ErrInvalidNote     = errors.New("invalid note")
	ErrInvalidRound    = errors.New("invalid round")
	ErrInvalidRanking  = errors.New("invalid ranking")
	ErrInvalidMember   = errors.New("invalid member")
)

type Store struct{ db *sql.DB }

func Open(ctx context.Context, path, schema string, books []byte) (*Store, error) {
	dsn := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)",
		path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// Serialise every access. With six users this costs nothing measurable and
	// removes "database is locked" as a category of bug, including from the
	// multi-statement transactions that rewrite a whole ranking.
	db.SetMaxOpenConns(1)

	if err := db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return nil, fmt.Errorf("apply schema: %w", err)
	}

	s := &Store{db: db}
	if err := s.addMissingColumns(ctx); err != nil {
		return nil, err
	}
	if err := s.seedBooks(ctx, books); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// ---------------------------------------------------------------- migrating ---

// The one schema change schema.sql cannot make by itself: adding a column to a
// table that already exists.
//
// Every statement in schema.sql is CREATE ... IF NOT EXISTS, which makes a new
// TABLE free and a new COLUMN a silent no-op — the file runs, the column is
// missing, and the first query mentioning it fails at runtime. That was an
// acceptable trade while this app had no users and "re-seed from empty" was a
// real option. It stopped being acceptable the moment it held reading history
// that cannot be recreated.
//
// SQLite has no ADD COLUMN IF NOT EXISTS, so the check is a table_info lookup.
// Deliberately not a migration framework: no version table, no down migrations,
// no ordering. Adding a column is the only thing it does, and anything more
// involved than that is a job for a hand-written statement on the server.
var addedColumns = []struct{ table, column, ddl string }{
	// Added once the club was already reading: Kindle and audiobook readers have
	// no page numbers to report. See the comment on shelf in schema.sql.
	{"shelf", "unit", "TEXT NOT NULL DEFAULT 'pages'"},
}

func (s *Store) addMissingColumns(ctx context.Context) error {
	for _, c := range addedColumns {
		has, err := s.hasColumn(ctx, c.table, c.column)
		if err != nil {
			return err
		}
		if has {
			continue
		}
		stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", c.table, c.column, c.ddl)
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}
	return nil
}

func (s *Store) hasColumn(ctx context.Context, table, column string) (bool, error) {
	// table and column are compile-time constants from addedColumns, never user
	// input — PRAGMA will not take a bound parameter for the table name.
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid        int
			name, typ  string
			notNull    int
			dflt       sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &primaryKey); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// ---------------------------------------------------------------- seeding ---

// rankParkingOffset moves every existing rank out of the range the catalogue
// uses, so that rewriting them cannot collide with the UNIQUE index on the way
// through. Any value above 100 would do; this one leaves a parked number
// obviously artificial if it is ever seen in a dump.
const rankParkingOffset = 1000

// seedBooks fills an empty catalogue, and reconciles one that is already there.
//
// It used to only fill, returning early the moment the table had rows — so the
// embedded file was read exactly once in the life of a database and ignored
// forever after. That was fine while the catalogue was believed correct. It was
// not: it had been curated against a secondary source, and against Penguin's
// published list 57 of the hundred ranks were wrong and fourteen of the books
// were not on that list at all.
//
// Correcting it by hand on the server was not practical, because `rank` is
// UNIQUE and the corrections collide with each other halfway through unless
// every row moves inside one transaction. So the reconcile lives here and runs
// at every boot. Against a database that already matches the file, every
// statement is a no-op.
func (s *Store) seedBooks(ctx context.Context, raw []byte) error {
	books, err := parseBooks(raw)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`UPDATE books SET rank = rank + ?`, rankParkingOffset); err != nil {
		return err
	}

	for _, b := range books {
		// Keyed by id, never by rank. A book's id is what every shelf row,
		// reading, note and placement references, and what its cover file is
		// named after; its rank is Penguin's readers' opinion and is free to
		// move underneath it.
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO books (id, rank, title, author, year, pages)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				rank   = excluded.rank,
				title  = excluded.title,
				author = excluded.author,
				year   = excluded.year,
				pages  = excluded.pages`,
			b.ID, b.Rank, b.Title, b.Author, b.Year, b.Pages); err != nil {
			return fmt.Errorf("seed book %q: %w", b.Title, err)
		}
	}

	// Anything still parked is a row whose id the file no longer knows about.
	// That cannot be reconciled by guessing — somebody may have written notes
	// against it — so fail at boot, loudly, rather than leave a book carrying
	// an absurd rank in the shelf.
	var orphans int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM books WHERE rank > ?`, rankParkingOffset).Scan(&orphans); err != nil {
		return err
	}
	if orphans > 0 {
		return fmt.Errorf("catalogue: %d book(s) in the database are not in books.json", orphans)
	}
	return tx.Commit()
}

// ---------------------------------------------------------------- members ---

type Member struct {
	ID           int64
	Name         string
	PasswordHash string
	Seq          int
	Active       bool
}

// ColourClass names a CSS class rather than emitting a colour, because the CSP
// forbids inline styles. The counterpart is the .c0-.c9 block at the bottom of
// app.css; adding a tenth member without adding a .c10 there silently gives
// them no colour.
func (m Member) ColourClass() string {
	return fmt.Sprintf("c%d", m.Seq%10)
}

func (m Member) Initials() string {
	r := []rune(m.Name)
	if len(r) == 0 {
		return "?"
	}
	return strings.ToUpper(string(r[0]))
}

func (s *Store) Members(ctx context.Context) ([]Member, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, password_hash, seq, active FROM members WHERE active = 1 ORDER BY seq, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ID, &m.Name, &m.PasswordHash, &m.Seq, &m.Active); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) Member(ctx context.Context, id int64) (*Member, error) {
	var m Member
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, password_hash, seq, active FROM members WHERE id = ? AND active = 1`, id).
		Scan(&m.ID, &m.Name, &m.PasswordHash, &m.Seq, &m.Active)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// MemberByName returns (nil, nil) for an unknown name. The caller must treat
// that identically to a wrong password — see Auth.Login.
func (s *Store) MemberByName(ctx context.Context, name string) (*Member, error) {
	m, err := s.memberByName(ctx, name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func (s *Store) memberByName(ctx context.Context, name string) (*Member, error) {
	var m Member
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, password_hash, seq, active FROM members WHERE name = ? AND active = 1`,
		strings.TrimSpace(name)).
		Scan(&m.ID, &m.Name, &m.PasswordHash, &m.Seq, &m.Active)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// ErrNameTaken is returned when a name is already in use, including by a
// deactivated account — those rows still hold rankings and notes, so their name
// cannot be handed to somebody else.
var ErrNameTaken = errors.New("that name is taken")

// CreateMember signs somebody up.
//
// seq counts every member ever, active or not, so two people never share a
// colour just because somebody left. It is the only thing seq is for.
func (s *Store) CreateMember(ctx context.Context, name, hash string) (*Member, error) {
	name = strings.TrimSpace(name)
	if err := validMemberName(name); err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var seq int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM members`).Scan(&seq); err != nil {
		return nil, err
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO members (name, password_hash, seq, active, created_at) VALUES (?, ?, ?, 1, ?)`,
		name, hash, seq, nowTS())
	if err != nil {
		// UNIQUE COLLATE NOCASE on name. Reported as a plain "taken" rather
		// than a constraint error, which would otherwise reach the user as
		// SQLite's own wording.
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("%w: %q", ErrNameTaken, name)
		}
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &Member{ID: id, Name: name, PasswordHash: hash, Seq: seq, Active: true}, nil
}

const maxNameLen = 40

func validMemberName(name string) error {
	switch {
	case name == "":
		return fmt.Errorf("%w: a name is required", ErrInvalidMember)
	case len([]rune(name)) > maxNameLen:
		return fmt.Errorf("%w: at most %d characters", ErrInvalidMember, maxNameLen)
	}
	// Control characters would wreck every list this name appears in, and are
	// never what somebody meant to type.
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: no control characters", ErrInvalidMember)
		}
	}
	return nil
}

// Deactivate removes a member from the club without deleting anything they
// wrote.
//
// It also opens any book they were the last holdout on. Leaving must release
// the discussions you were blocking, or walking away would seal them for
// everybody permanently — which is the exact failure the active flag exists to
// prevent, and it would be perverse to reintroduce it at the moment somebody
// leaves.
func (s *Store) Deactivate(ctx context.Context, memberID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `UPDATE members SET active = 0 WHERE id = ? AND active = 1`, memberID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return sql.ErrNoRows
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO unlocks (book_id, at)
		SELECT b.id, ?
		FROM books b
		WHERE (SELECT count(*) FROM members WHERE active = 1) > 0
		  AND (SELECT count(*) FROM shelf s JOIN members m ON m.id = s.member_id
		       WHERE s.book_id = b.id AND s.state IN ('finished', 'abandoned') AND m.active = 1)
		      >= (SELECT count(*) FROM members WHERE active = 1)`, nowTS()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) MemberCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM members WHERE active = 1`).Scan(&n)
	return n, err
}

// ------------------------------------------------------------------ books ---

type Book struct {
	ID     int64
	Rank   int
	Title  string
	Author string
	Year   int
	Pages  int
}

// YearLabel formats first publication. Two books on the list predate the era,
// so a negative year is data, not corruption.
func (b Book) YearLabel() string {
	if b.Year < 0 {
		return fmt.Sprintf("c. %d BC", -b.Year)
	}
	return fmt.Sprintf("%d", b.Year)
}

// Cover is the path to this book's cover image. Whether the file actually
// exists is decided once at boot (see Server.covers) rather than per request.
func (b Book) Cover() string {
	return fmt.Sprintf("/static/covers/%03d.jpg", b.ID)
}

func (s *Store) Books(ctx context.Context) ([]Book, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, rank, title, author, year, pages FROM books ORDER BY rank`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Book
	for rows.Next() {
		var b Book
		if err := rows.Scan(&b.ID, &b.Rank, &b.Title, &b.Author, &b.Year, &b.Pages); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) Book(ctx context.Context, id int64) (*Book, error) {
	var b Book
	err := s.db.QueryRowContext(ctx,
		`SELECT id, rank, title, author, year, pages FROM books WHERE id = ?`, id).
		Scan(&b.ID, &b.Rank, &b.Title, &b.Author, &b.Year, &b.Pages)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// ------------------------------------------------------------------ shelf ---

const (
	StateReading   = "reading"
	StateFinished  = "finished"
	StateAbandoned = "abandoned"

	// How a member counts their way through a book.
	UnitPages   = "pages"
	UnitPercent = "percent"
	// UnitChapters is for somebody listening to an audiobook, who has chapter
	// numbers and nothing else. Their "edition" is as many units long as their
	// recording has chapters, so the arithmetic needs no new case either.
	//
	// It is off by one from the other two, and that is the whole of it:
	// reporting chapter n means "I have finished n-1 and I am now in n", so the
	// position it stands for is the boundary BEFORE chapter n. Reported and
	// Position are the only two places that know.
	UnitChapters = "chapters"

	// A percent reader's "edition" is a hundred units long, which is what makes
	// every existing calculation correct for them without a special case.
	percentScale = 100
)

type ShelfEntry struct {
	MemberID     int64
	BookID       int64
	State        string
	EditionPages int    // 0 when the member never said how long their copy is
	Unit         string // UnitPages, UnitPercent or UnitChapters
	StartedAt    time.Time
	FinishedAt   time.Time // zero unless State is finished or abandoned
}

// TracksPercent reports whether this member reads this book without page
// numbers — a Kindle, or an audiobook. It changes what is printed and nothing
// else: the arithmetic is in fractions either way.
func (e ShelfEntry) TracksPercent() bool { return e.Unit == UnitPercent }

// TracksChapters reports whether this member is counting this book in chapters
// — an audiobook, where chapter numbers are the only position there is.
func (e ShelfEntry) TracksChapters() bool { return e.Unit == UnitChapters }

// Position turns the number a member just reported into a position in their own
// edition, and Reported turns one back into the number to show them. They are
// each other's inverse, and the identity for a page or a percent reader.
//
// For somebody counting in chapters they differ by one. Reporting chapter n
// means they have just finished chapter n-1, so their position is the boundary
// before n: chapter 1 is the very start of the book, and chapter N — the last
// one — is (N-1)/N of the way in rather than the end. Reaching the end is what
// finishing the book says.
//
// Everything else in the application works in positions and knows nothing about
// this. Keep it that way: a second place that adds or subtracts a one is how
// somebody's marginal note ends up a chapter away from where they pinned it.
func (e ShelfEntry) Position(reported int) int {
	if e.TracksChapters() {
		return reported - 1
	}
	return reported
}

// Reported is Position's inverse — see its comment.
func (e ShelfEntry) Reported(position int) int {
	if e.TracksChapters() {
		return position + 1
	}
	return position
}

// Scale is the number a reading is out of: their edition's length, or 100 for
// somebody counting in percent.
func (e ShelfEntry) Scale(fallback int) int { return e.Pages(fallback) }

// Done reports whether this entry counts towards unlocking the book.
//
// Abandoning counts. It has to: the vault opens when everybody is done, and
// without this one person giving up on Ulysses would seal that discussion for
// the rest of their lives.
func (e ShelfEntry) Done() bool {
	return e.State == StateFinished || e.State == StateAbandoned
}

// Pages is the length of this member's own copy, falling back to the
// catalogue's reference count when they never said. Never returns 0, so it is
// always safe to divide by.
func (e ShelfEntry) Pages(fallback int) int {
	if e.EditionPages > 0 {
		return e.EditionPages
	}
	if fallback > 0 {
		return fallback
	}
	return 1
}

func (s *Store) Shelf(ctx context.Context, memberID int64) (map[int64]ShelfEntry, error) {
	entries, err := s.shelfWhere(ctx, `WHERE member_id = ?`, memberID)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]ShelfEntry, len(entries))
	for _, e := range entries {
		out[e.BookID] = e
	}
	return out, nil
}

// AllShelf is every row for every member. It is 600 rows at the absolute
// maximum, so the pages that need the whole club's state load it once rather
// than querying per member.
func (s *Store) AllShelf(ctx context.Context) ([]ShelfEntry, error) {
	return s.shelfWhere(ctx, ``)
}

func (s *Store) ShelfFor(ctx context.Context, memberID, bookID int64) (ShelfEntry, bool, error) {
	entries, err := s.shelfWhere(ctx, `WHERE member_id = ? AND book_id = ?`, memberID, bookID)
	if err != nil || len(entries) == 0 {
		return ShelfEntry{}, false, err
	}
	return entries[0], true, nil
}

func (s *Store) shelfWhere(ctx context.Context, where string, args ...any) ([]ShelfEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT member_id, book_id, state, coalesce(edition_pages, 0), unit,
		        started_at, coalesce(finished_at, '')
		 FROM shelf `+where+` ORDER BY book_id, member_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ShelfEntry
	for rows.Next() {
		var (
			e           ShelfEntry
			started     string
			finishedRaw string
		)
		if err := rows.Scan(&e.MemberID, &e.BookID, &e.State, &e.EditionPages, &e.Unit, &started, &finishedRaw); err != nil {
			return nil, err
		}
		e.StartedAt = parseTS(started)
		if finishedRaw != "" {
			e.FinishedAt = parseTS(finishedRaw)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetState starts, finishes or abandons a book.
//
// editionPages is remembered on the first write that supplies it and is never
// cleared by a later write that omits it — finishing a book must not throw away
// the page count that every marginal note on it was anchored against.
func (s *Store) SetState(ctx context.Context, memberID, bookID int64, state, unit string, editionPages int) error {
	switch state {
	case StateReading, StateFinished, StateAbandoned:
	default:
		return fmt.Errorf("%w: %q is not a reading state", ErrInvalidState, state)
	}
	switch unit {
	case "", UnitPages, UnitPercent, UnitChapters:
	default:
		return fmt.Errorf("%w: %q is not a way of counting", ErrInvalidState, unit)
	}
	if editionPages < 0 || editionPages > 20000 {
		return fmt.Errorf("%w: %d is not a believable page count", ErrInvalidState, editionPages)
	}
	// Somebody counting in percent has a hundred-unit "edition", which is what
	// makes every downstream calculation work without knowing about them.
	if unit == UnitPercent {
		editionPages = percentScale
	}
	// A chapter reader's scale is how many chapters their recording has, and
	// unlike a page count it cannot be guessed at: falling back to the
	// catalogue's page count would read "chapter 12 of 480". There is nothing
	// sensible to default to, so it is required rather than inferred.
	if unit == UnitChapters && editionPages <= 0 {
		return fmt.Errorf("%w: counting in chapters needs to know how many chapters", ErrInvalidState)
	}

	now := nowTS()
	var finished any
	if state != StateReading {
		finished = now
	}
	var pages any
	if editionPages > 0 {
		pages = editionPages
	}
	var newUnit any
	if unit != "" {
		newUnit = unit
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// What the readings already logged are measured against, before this write.
	var oldScale int
	err = tx.QueryRowContext(ctx,
		`SELECT coalesce(edition_pages, 0) FROM shelf WHERE member_id = ? AND book_id = ?`,
		memberID, bookID).Scan(&oldScale)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO shelf (member_id, book_id, state, edition_pages, unit, started_at, finished_at)
		VALUES (?, ?, ?, ?, coalesce(?, 'pages'), ?, ?)
		ON CONFLICT(member_id, book_id) DO UPDATE SET
			state         = excluded.state,
			edition_pages = coalesce(excluded.edition_pages, shelf.edition_pages),
			unit          = coalesce(?, shelf.unit),
			finished_at   = excluded.finished_at`,
		memberID, bookID, state, pages, newUnit, now, finished, newUnit); err != nil {
		return err
	}

	// Rescale anything already logged if the yardstick just changed.
	//
	// Readings are stored as raw numbers and turned into a position in the book
	// by dividing at display time, so switching from a 300-page paperback to a
	// Kindle would otherwise reinterpret "page 150" as 150% and clamp every past
	// reading to the end of the book. Somebody WILL start a book on paper and
	// finish it on a phone.
	var (
		scale     int
		unitAfter string
	)
	if err := tx.QueryRowContext(ctx,
		`SELECT coalesce(edition_pages, 0), unit FROM shelf WHERE member_id = ? AND book_id = ?`,
		memberID, bookID).Scan(&scale, &unitAfter); err != nil {
		return err
	}
	if oldScale > 0 && scale > 0 && scale != oldScale {
		// The clamp is the furthest position the NEW unit can express, which is
		// not always its scale: chapter positions run 0 to N-1, because
		// reporting the last chapter means standing at its start. Clamping to N
		// instead rescaled somebody sitting on the last page of a paperback into
		// "chapter 62 of 61" — and left the progress field holding a 62 that its
		// own max attribute rejects, so she could not log anything until she
		// changed unit again. Position says where a reported number lands, so
		// the last reportable number lands on the last valid position.
		ceiling := ShelfEntry{Unit: unitAfter}.Position(scale)
		if _, err := tx.ExecContext(ctx, `
			UPDATE progress
			SET page = max(0, min(?, cast(round(page * 1.0 * ? / ?) AS INTEGER)))
			WHERE member_id = ? AND book_id = ?`,
			ceiling, scale, oldScale, memberID, bookID); err != nil {
			return err
		}
	}

	// If that was the last holdout, the vault opens — and the fact is recorded
	// here, in the same transaction, rather than recomputed later.
	//
	// It has to happen at this exact moment. The live condition compares
	// against the number of active members, so somebody joining between the
	// last finish and the first page view would push the denominator up and
	// silently re-seal a book that had already opened. Writing the latch on the
	// finish closes that window entirely.
	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO unlocks (book_id, at)
		SELECT ?, ?
		WHERE (SELECT count(*) FROM members WHERE active = 1) > 0
		  AND (SELECT count(*) FROM shelf s JOIN members m ON m.id = s.member_id
		       WHERE s.book_id = ? AND s.state IN ('finished', 'abandoned') AND m.active = 1)
		      >= (SELECT count(*) FROM members WHERE active = 1)`,
		bookID, now, bookID); err != nil {
		return err
	}
	return tx.Commit()
}

// --------------------------------------------------------------- progress ---

type Reading struct {
	MemberID int64
	BookID   int64
	Page     int
	At       time.Time
}

// LogProgress records where somebody is. The number is a page, a percentage for
// a reader with no page numbers, or a chapter for somebody listening to one —
// whichever of the three this member reports for this book, which is the only
// thing the store needs to know to turn it into a position.
func (s *Store) LogProgress(ctx context.Context, memberID, bookID int64, reported int) error {
	if reported < 0 || reported > 20000 {
		return fmt.Errorf("%w: %d is not a position in a book", ErrInvalidProgress, reported)
	}
	entry, ok, err := s.ShelfFor(ctx, memberID, bookID)
	if err != nil {
		return err
	}
	// Reported chapter n is the boundary before it, so the stored position runs
	// 0 to N-1 and chapter 0 is not somewhere anybody can be.
	if entry.TracksChapters() && reported < 1 {
		return fmt.Errorf("%w: %d is not a chapter", ErrInvalidProgress, reported)
	}
	if ok && entry.EditionPages > 0 && reported > entry.EditionPages {
		switch {
		case entry.TracksPercent():
			return fmt.Errorf("%w: %d%% is past the end", ErrInvalidProgress, reported)
		case entry.TracksChapters():
			return fmt.Errorf("%w: chapter %d is past the end of your %d-chapter recording",
				ErrInvalidProgress, reported, entry.EditionPages)
		}
		return fmt.Errorf("%w: page %d is past the end of your %d-page copy",
			ErrInvalidProgress, reported, entry.EditionPages)
	}
	// The one conversion in the application. Everything downstream — the chart,
	// the projection, the marginalia gate — reads positions and is already
	// correct for all three ways of counting.
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO progress (member_id, book_id, page, at) VALUES (?, ?, ?, ?)`,
		memberID, bookID, entry.Position(reported), nowTS())
	return err
}

// ProgressFor is the full series for one book, every member, oldest first —
// exactly the shape the pace chart consumes.
//
// Ties are broken on id throughout this file. Timestamps have millisecond
// precision, so two rows written in the same millisecond compare equal, and
// "ORDER BY at" alone would then return them in whatever order SQLite felt
// like — a list that reshuffles between reloads, and worse, a LatestPage that
// picks the wrong reading. id is monotonic, so it settles every tie correctly.
func (s *Store) ProgressFor(ctx context.Context, bookID int64) ([]Reading, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT member_id, book_id, page, at FROM progress WHERE book_id = ? ORDER BY at, id`, bookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reading
	for rows.Next() {
		var (
			r  Reading
			at string
		)
		if err := rows.Scan(&r.MemberID, &r.BookID, &r.Page, &at); err != nil {
			return nil, err
		}
		r.At = parseTS(at)
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestPage is a member's current position in a book, and 0 if they have never
// logged one. This is what gates the marginalia reveal.
func (s *Store) LatestPage(ctx context.Context, memberID, bookID int64) (int, error) {
	var page sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT page FROM progress WHERE member_id = ? AND book_id = ? ORDER BY at DESC, id DESC LIMIT 1`,
		memberID, bookID).Scan(&page)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return int(page.Int64), nil
}

// ------------------------------------------------------------------ votes ---

type Vote struct {
	VoterID  int64
	WinnerID int64
	LoserID  int64
	At       time.Time
}

func (s *Store) AddVote(ctx context.Context, voterID, winnerID, loserID int64) error {
	if winnerID == loserID || winnerID <= 0 || loserID <= 0 {
		return fmt.Errorf("%w: a book cannot beat itself", ErrInvalidRanking)
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO votes (voter_id, winner_id, loser_id, at) VALUES (?, ?, ?, ?)`,
		voterID, winnerID, loserID, nowTS())
	return err
}

// Votes is one member's whole comparison history, oldest first. Order matters:
// a later vote on the same pair overrides an earlier one, which is how asking a
// duel again lets somebody change their mind.
func (s *Store) Votes(ctx context.Context, voterID int64) ([]Vote, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT voter_id, winner_id, loser_id, at FROM votes WHERE voter_id = ? ORDER BY at, id`, voterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Vote
	for rows.Next() {
		var (
			v  Vote
			at string
		)
		if err := rows.Scan(&v.VoterID, &v.WinnerID, &v.LoserID, &at); err != nil {
			return nil, err
		}
		v.At = parseTS(at)
		out = append(out, v)
	}
	return out, rows.Err()
}

// --------------------------------------------------------------- rankings ---

// Ranking is a member's ordered book ids, best first.
func (s *Store) Ranking(ctx context.Context, memberID int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT book_id FROM rankings WHERE member_id = ? ORDER BY position`, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// AllRankings is every active member's ordered list.
//
// Active only, deliberately, and it is the same line the vault and the taste
// matrix draw. "Ours" is the canon of the club as it stands, so somebody who
// has left does not keep a vote in it. What they wrote stays — a verdict is a
// record of a conversation that happened — but a ranking is a live opinion, and
// they are not here to hold it any more.
func (s *Store) AllRankings(ctx context.Context) (map[int64][]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.member_id, r.book_id
		FROM rankings r JOIN members m ON m.id = r.member_id
		WHERE m.active = 1
		ORDER BY r.member_id, r.position`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]int64{}
	for rows.Next() {
		var member, book int64
		if err := rows.Scan(&member, &book); err != nil {
			return nil, err
		}
		out[member] = append(out[member], book)
	}
	return out, rows.Err()
}

// SaveRanking replaces a member's whole list.
//
// Deliberately a full rewrite rather than an incremental shift. At most a
// hundred rows, inside one transaction, and it is what makes the unique index
// on (member_id, position) affordable — an incremental
// "UPDATE ... SET position = position + 1" collides with that index, because
// SQLite does not promise the order it applies updates in.
func (s *Store) SaveRanking(ctx context.Context, memberID int64, order []int64) error {
	seen := map[int64]bool{}
	for _, id := range order {
		if id <= 0 {
			return fmt.Errorf("%w: book id %d", ErrInvalidRanking, id)
		}
		if seen[id] {
			return fmt.Errorf("%w: book %d appears twice", ErrInvalidRanking, id)
		}
		seen[id] = true
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM rankings WHERE member_id = ?`, memberID); err != nil {
		return err
	}
	for i, id := range order {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO rankings (member_id, book_id, position) VALUES (?, ?, ?)`,
			memberID, id, i+1); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ------------------------------------------------------------------ notes ---

const (
	KindVerdict = "verdict"
	KindMargin  = "margin"
)

type Note struct {
	ID        int64
	MemberID  int64
	BookID    int64
	Kind      string
	AnchorPct float64 // meaningful only for KindMargin
	Body      string
	At        time.Time
}

const maxNoteBytes = 20000

func (s *Store) SaveVerdict(ctx context.Context, memberID, bookID int64, body string) error {
	body = strings.TrimSpace(body)
	if body == "" {
		return fmt.Errorf("%w: a verdict cannot be empty", ErrInvalidNote)
	}
	if len(body) > maxNoteBytes {
		return fmt.Errorf("%w: that is longer than the book", ErrInvalidNote)
	}
	// Upsert, because a verdict is a single evolving document that you keep
	// editing until the book unlocks.
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO notes (member_id, book_id, kind, anchor_pct, body, at)
		VALUES (?, ?, 'verdict', NULL, ?, ?)
		ON CONFLICT(member_id, book_id) WHERE kind = 'verdict'
		DO UPDATE SET body = excluded.body, at = excluded.at`,
		memberID, bookID, body, nowTS())
	return err
}

func (s *Store) AddMargin(ctx context.Context, memberID, bookID int64, anchorPct float64, body string) error {
	body = strings.TrimSpace(body)
	if body == "" {
		return fmt.Errorf("%w: an empty note", ErrInvalidNote)
	}
	if len(body) > maxNoteBytes {
		return fmt.Errorf("%w: that is longer than the book", ErrInvalidNote)
	}
	if anchorPct < 0 || anchorPct > 100 || anchorPct != anchorPct {
		return fmt.Errorf("%w: %.1f%% is not a position in a book", ErrInvalidNote, anchorPct)
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO notes (member_id, book_id, kind, anchor_pct, body, at) VALUES (?, ?, 'margin', ?, ?, ?)`,
		memberID, bookID, anchorPct, body, nowTS())
	return err
}

// MyVerdict is always visible to its author, sealed or not.
func (s *Store) MyVerdict(ctx context.Context, memberID, bookID int64) (Note, bool, error) {
	var (
		n  Note
		at string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, member_id, book_id, body, at FROM notes
		 WHERE member_id = ? AND book_id = ? AND kind = 'verdict'`, memberID, bookID).
		Scan(&n.ID, &n.MemberID, &n.BookID, &n.Body, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return Note{}, false, nil
	}
	if err != nil {
		return Note{}, false, err
	}
	n.Kind = KindVerdict
	n.At = parseTS(at)
	return n, true, nil
}

// Verdicts returns everybody's verdicts on a book, and requires TWO things that
// are easy to mistake for one.
//
//  1. The club has opened the book — everybody active is finished or abandoned,
//     or it was latched open earlier.
//  2. The viewer has read it themselves.
//
// The second condition is not redundant, and leaving it out was a real bug.
// With a fixed roster "the club is done" implied "you are done", so the two
// collapsed into one. They come apart the moment somebody joins late: a club of
// two finishes a book and opens it, two more friends join next week, and
// without this they would open the page and be handed a full discussion of a
// book they have not started. The latch exists so a late joiner cannot RE-SEAL
// a finished discussion; it must not become a way to spoil them instead.
//
// Both conditions live in this one statement rather than in the caller. There
// is no ordering of calls, no forgotten guard, and no future refactor that can
// make this function hand back something it should not.
//
// Your own verdict is not served from here — see MyVerdict — so you can always
// read and edit your own while a book is sealed.
func (s *Store) Verdicts(ctx context.Context, bookID, viewerID int64) ([]Note, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT n.id, n.member_id, n.book_id, n.body, n.at
		FROM notes n
		WHERE n.book_id = ?
		  AND n.kind = 'verdict'
		  -- The club has opened this book: latched, or everybody is done now.
		  AND (EXISTS (SELECT 1 FROM unlocks u WHERE u.book_id = n.book_id)
		       OR ((SELECT count(*) FROM members WHERE active = 1) > 0
		           AND (SELECT count(*) FROM shelf s JOIN members m ON m.id = s.member_id
		                WHERE s.book_id = n.book_id
		                  AND s.state IN ('finished', 'abandoned')
		                  AND m.active = 1)
		               >= (SELECT count(*) FROM members WHERE active = 1)))
		  -- AND the person asking has read it themselves.
		  AND EXISTS (SELECT 1 FROM shelf v
		              WHERE v.book_id = n.book_id AND v.member_id = ?
		                AND v.state IN ('finished', 'abandoned'))
		ORDER BY n.at, n.id`, bookID, viewerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Note
	for rows.Next() {
		var (
			n  Note
			at string
		)
		if err := rows.Scan(&n.ID, &n.MemberID, &n.BookID, &n.Body, &at); err != nil {
			return nil, err
		}
		n.Kind = KindVerdict
		n.At = parseTS(at)
		out = append(out, n)
	}
	return out, rows.Err()
}

// Unlocked reports whether a book's vault has opened: either it has been
// latched open, or every active member is done with it right now.
//
// It asks the same question as the subquery in Verdicts and exists only so a
// page can say so in words. Never use it as a guard before fetching — Verdicts
// already is one, which is the whole point of how that query is written.
func (s *Store) Unlocked(ctx context.Context, bookID int64) (bool, error) {
	var latched, done, total int
	err := s.db.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM unlocks WHERE book_id = ?),
		       (SELECT count(*) FROM shelf s JOIN members m ON m.id = s.member_id
		        WHERE s.book_id = ? AND s.state IN ('finished', 'abandoned') AND m.active = 1),
		       (SELECT count(*) FROM members WHERE active = 1)`,
		bookID, bookID).Scan(&latched, &done, &total)
	return latched > 0 || (total > 0 && done >= total), err
}

// LatchedOpen is the set of books whose vault has been recorded as open. The
// round page needs the whole set at once rather than a query per book.
func (s *Store) LatchedOpen(ctx context.Context) (map[int64]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT book_id FROM unlocks`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// Margins returns the marginal notes on a book that this reader has earned the
// right to see: their own, plus everybody's up to the point the reader has
// reached. The comparison is in percent because six editions have six
// different page counts.
func (s *Store) Margins(ctx context.Context, bookID, readerID int64, readerPct float64) ([]Note, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, member_id, book_id, anchor_pct, body, at
		FROM notes
		WHERE book_id = ? AND kind = 'margin' AND (member_id = ? OR anchor_pct <= ?)
		ORDER BY anchor_pct, at, id`, bookID, readerID, readerPct)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Note
	for rows.Next() {
		var (
			n  Note
			at string
		)
		if err := rows.Scan(&n.ID, &n.MemberID, &n.BookID, &n.AnchorPct, &n.Body, &at); err != nil {
			return nil, err
		}
		n.Kind = KindMargin
		n.At = parseTS(at)
		out = append(out, n)
	}
	return out, rows.Err()
}

// HiddenMargins counts what is waiting further in — shown as "3 notes ahead of
// you" so a reader knows there is something to catch up to, without learning
// anything about it.
func (s *Store) HiddenMargins(ctx context.Context, bookID, readerID int64, readerPct float64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
		SELECT count(*) FROM notes
		WHERE book_id = ? AND kind = 'margin' AND member_id <> ? AND anchor_pct > ?`,
		bookID, readerID, readerPct).Scan(&n)
	return n, err
}

// ----------------------------------------------------------------- rounds ---

type Round struct {
	ID        int64
	BookID    int64
	TargetOn  time.Time
	CreatedAt time.Time
	ClosedAt  time.Time
}

func (s *Store) OpenRound(ctx context.Context, bookID int64, targetOn string) error {
	target, err := time.Parse(dateFormat, strings.TrimSpace(targetOn))
	if err != nil {
		return fmt.Errorf("%w: %q is not a date", ErrInvalidRound, targetOn)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO rounds (book_id, target_on, created_at) VALUES (?, ?, ?)`,
		bookID, target.Format(dateFormat), nowTS())
	return err
}

// CurrentRound is the newest open one, or (zero, false) when the club is
// between books.
func (s *Store) CurrentRound(ctx context.Context) (Round, bool, error) {
	var (
		r       Round
		target  string
		created string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, book_id, target_on, created_at FROM rounds
		 WHERE closed_at IS NULL ORDER BY created_at DESC, id DESC LIMIT 1`).
		Scan(&r.ID, &r.BookID, &target, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Round{}, false, nil
	}
	if err != nil {
		return Round{}, false, err
	}
	r.TargetOn, _ = time.Parse(dateFormat, target)
	r.CreatedAt = parseTS(created)
	return r, true, nil
}

func (s *Store) CloseRound(ctx context.Context, id int64) error {
	return s.mustAffect(ctx, `UPDATE rounds SET closed_at = ? WHERE id = ? AND closed_at IS NULL`, nowTS(), id)
}

// ---------------------------------------------------------------- helpers ---

// mustAffect turns "nothing happened" into an error. A silent zero-row update
// is how a stale id or a lost race looks like success.
func (s *Store) mustAffect(ctx context.Context, query string, args ...any) error {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func nowTS() string { return time.Now().UTC().Format(tsFormat) }

// parseTS accepts the canonical format first, then the looser ones, so a row
// written by hand during debugging does not read back as the zero time.
func parseTS(s string) time.Time {
	for _, layout := range []string{tsFormat, time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
