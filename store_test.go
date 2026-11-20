package main

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
)

var testRoster = []string{"Leo", "Ben", "Mia"}

// newTestStore opens a real SQLite file in a temp directory, seeds the real
// catalogue, and signs up three members. No mocks and no in-memory fake: the
// gating that matters most in this app is written in SQL, so a test that did not
// execute SQL would be testing nothing.
func newTestStore(t *testing.T) (*Store, []Member, []Book) {
	t.Helper()
	ctx := context.Background()

	s, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"), schemaSQL, booksJSON)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	for _, name := range testRoster {
		join(t, s, name)
	}
	members, err := s.Members(ctx)
	if err != nil {
		t.Fatalf("members: %v", err)
	}
	if len(members) != len(testRoster) {
		t.Fatalf("signed up %d members, want %d", len(members), len(testRoster))
	}
	books, err := s.Books(ctx)
	if err != nil {
		t.Fatalf("books: %v", err)
	}
	return s, members, books
}

// join signs somebody up with a cheap stand-in for a hash. Tests that care about
// real password verification build their own through HashPassword.
func join(t *testing.T, s *Store, name string) *Member {
	t.Helper()
	m, err := s.CreateMember(context.Background(), name, "argon2id$x")
	if err != nil {
		t.Fatalf("create member %q: %v", name, err)
	}
	return m
}

func TestCatalogueSeedsAllHundred(t *testing.T) {
	_, _, books := newTestStore(t)
	if len(books) != 100 {
		t.Fatalf("seeded %d books, want 100", len(books))
	}
	seen := map[int64]bool{}
	for i, b := range books {
		if b.Rank != i+1 {
			t.Fatalf("book %d has rank %d; Books() must come back in Penguin order", i, b.Rank)
		}
		// id and rank are deliberately NOT the same number any more. They were
		// until the catalogue was corrected against Penguin's published list,
		// which moved 57 of the hundred; ids had to stay put because every
		// shelf row, reading, note and placement references one, and because
		// the cover files are named after them.
		if seen[b.ID] {
			t.Errorf("%q: id %d is used twice", b.Title, b.ID)
		}
		seen[b.ID] = true
		// Covers are "%03d.jpg" of the id, so an id outside three digits would
		// silently stop resolving.
		if b.ID < 1 || b.ID > 999 {
			t.Errorf("%q: id %d does not fit the %%03d cover filename", b.Title, b.ID)
		}
	}
}

// TestTheCatalogueIsCorrectedOnAnExistingDatabase — the catalogue shipped
// wrong: curated against a secondary source, it had 57 of the hundred ranks
// adrift from Penguin's published list and fourteen books that were not on it.
// Seeding used to run only against an empty table, so a live database would
// have kept the bad list forever. It now reconciles by id at every boot, and
// the point of doing it by id is that nobody's reading survives being
// renumbered.
func TestTheCatalogueIsCorrectedOnAnExistingDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "corrected.db")

	before := []byte(`[
		{"id":1,"rank":1,"title":"The Great Gatsby","author":"F. Scott Fitzgerald","year":1925,"pages":192},
		{"id":2,"rank":2,"title":"Zen and the Art of Motorcycle Maintenance","author":"Robert M. Pirsig","year":1974,"pages":448},
		{"id":3,"rank":3,"title":"Pride and Prejudice","author":"Jane Austen","year":1813,"pages":480}]`)

	first, err := Open(ctx, path, schemaSQL, before)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	me := join(t, first, "Nora")
	if err := first.SetState(ctx, me.ID, 1, StateReading, UnitPages, 300); err != nil {
		t.Fatal(err)
	}
	if err := first.LogProgress(ctx, me.ID, 1, 120); err != nil {
		t.Fatal(err)
	}
	first.Close()

	// The same ids, the real ranks, and the book that was never on the list
	// replaced by one that is.
	after := []byte(`[
		{"id":1,"rank":3,"title":"The Great Gatsby","author":"F. Scott Fitzgerald","year":1925,"pages":192},
		{"id":2,"rank":2,"title":"To Kill a Mockingbird","author":"Harper Lee","year":1960,"pages":320},
		{"id":3,"rank":1,"title":"Pride and Prejudice","author":"Jane Austen","year":1813,"pages":480}]`)

	second, err := Open(ctx, path, schemaSQL, after)
	if err != nil {
		t.Fatalf("reopening with the corrected catalogue: %v", err)
	}
	defer second.Close()

	books, err := second.Books(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(books) != 3 {
		t.Fatalf("the reconcile left %d books, want 3", len(books))
	}
	want := []struct {
		rank  int
		id    int64
		title string
	}{{1, 3, "Pride and Prejudice"}, {2, 2, "To Kill a Mockingbird"}, {3, 1, "The Great Gatsby"}}
	for i, w := range want {
		if books[i].Rank != w.rank || books[i].ID != w.id || books[i].Title != w.title {
			t.Errorf("position %d is id %d rank %d %q; want id %d rank %d %q",
				i, books[i].ID, books[i].Rank, books[i].Title, w.id, w.rank, w.title)
		}
	}

	// And the reading written before the correction still points at the same
	// book, which is the entire reason the reconcile is keyed on id.
	entry, ok, err := second.ShelfFor(ctx, me.ID, 1)
	if err != nil || !ok {
		t.Fatalf("the shelf row did not survive the correction: ok=%v err=%v", ok, err)
	}
	if entry.State != StateReading || entry.EditionPages != 300 {
		t.Errorf("the shelf row changed: %+v", entry)
	}
	if page, err := second.LatestPage(ctx, me.ID, 1); err != nil || page != 120 {
		t.Errorf("the logged reading is %d, want 120 (err %v)", page, err)
	}
}

// TestABookTheCatalogueNoLongerKnowsIsRefused — a row whose id has vanished
// from books.json cannot be reconciled by guessing, because somebody may have
// written against it. Boot must fail rather than leave it carrying a parked
// rank in the middle of the shelf.
func TestABookTheCatalogueNoLongerKnowsIsRefused(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "orphan.db")

	two := []byte(`[
		{"id":1,"rank":1,"title":"A","author":"X","year":1900,"pages":10},
		{"id":2,"rank":2,"title":"B","author":"Y","year":1900,"pages":10}]`)
	first, err := Open(ctx, path, schemaSQL, two)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	first.Close()

	one := []byte(`[{"id":1,"rank":1,"title":"A","author":"X","year":1900,"pages":10}]`)
	second, err := Open(ctx, path, schemaSQL, one)
	if err == nil {
		second.Close()
		t.Fatal("a book missing from the catalogue was accepted silently")
	}
	if !strings.Contains(err.Error(), "not in books.json") {
		t.Errorf("unhelpful error: %v", err)
	}
}

func TestSchemaIsIdempotentAndSeedsOnce(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "twice.db")

	first, err := Open(ctx, path, schemaSQL, booksJSON)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	joined := join(t, first, "Leo")
	first.Close()

	second, err := Open(ctx, path, schemaSQL, booksJSON)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer second.Close()

	members, err := second.Members(ctx)
	if err != nil {
		t.Fatalf("members: %v", err)
	}
	if len(members) != 1 {
		t.Fatalf("the club has %d members after a reopen, want 1", len(members))
	}
	m, err := second.Member(ctx, joined.ID)
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	if m.PasswordHash != "argon2id$x" {
		t.Error("reopening the database disturbed a stored password")
	}
	if n, err := second.MemberCount(ctx); err != nil || n != 1 {
		t.Fatalf("member count is %d after reopen", n)
	}
}

func TestBadCatalogueIsRefused(t *testing.T) {
	cases := map[string]string{
		"duplicate rank":  `[{"id":1,"rank":1,"title":"A","author":"X","year":1900,"pages":10},{"id":2,"rank":1,"title":"B","author":"Y","year":1900,"pages":10}]`,
		"duplicate title": `[{"id":1,"rank":1,"title":"A","author":"X","year":1900,"pages":10},{"id":2,"rank":2,"title":"A","author":"Y","year":1900,"pages":10}]`,
		"missing year":    `[{"id":1,"rank":1,"title":"A","author":"X","pages":10}]`,
		"zero pages":      `[{"id":1,"rank":1,"title":"A","author":"X","year":1900,"pages":0}]`,
		"empty author":    `[{"id":1,"rank":1,"title":"A","author":"","year":1900,"pages":10}]`,
		"empty":           `[]`,
		"duplicate id":    `[{"id":1,"rank":1,"title":"A","author":"X","year":1900,"pages":10},{"id":1,"rank":2,"title":"B","author":"Y","year":1900,"pages":10}]`,
		"unknown field":   `[{"rank":1,"title":"A","author":"X","year":1900,"pages":10,"isbn":"x"}]`,
	}
	for name, raw := range cases {
		if _, err := parseBooks([]byte(raw)); err == nil {
			t.Errorf("%s: accepted a catalogue it should have refused", name)
		}
	}
	if _, err := parseBooks(booksJSON); err != nil {
		t.Fatalf("the real catalogue is invalid: %v", err)
	}
}

func TestEditionPagesSurviveFinishing(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	if err := s.SetState(ctx, me, book, StateReading, UnitPages, 412); err != nil {
		t.Fatalf("start: %v", err)
	}
	// Finishing posts no page count. If that cleared it, every marginal note
	// anchored against this edition would silently re-anchor to the catalogue's
	// reference length.
	if err := s.SetState(ctx, me, book, StateFinished, UnitPages, 0); err != nil {
		t.Fatalf("finish: %v", err)
	}

	entry, ok, err := s.ShelfFor(ctx, me, book)
	if err != nil || !ok {
		t.Fatalf("shelf: %v ok=%v", err, ok)
	}
	if entry.EditionPages != 412 {
		t.Fatalf("edition_pages is %d after finishing, want 412", entry.EditionPages)
	}
	if entry.FinishedAt.IsZero() {
		t.Error("finished_at was not set")
	}
}

func TestInvalidWritesAreRefused(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	if err := s.SetState(ctx, me, book, "pondering", UnitPages, 0); !errors.Is(err, ErrInvalidState) {
		t.Errorf("bogus state: got %v, want ErrInvalidState", err)
	}
	if err := s.LogProgress(ctx, me, book, -5); !errors.Is(err, ErrInvalidProgress) {
		t.Errorf("negative page: got %v, want ErrInvalidProgress", err)
	}
	if err := s.SaveVerdict(ctx, me, book, "   "); !errors.Is(err, ErrInvalidNote) {
		t.Errorf("blank verdict: got %v, want ErrInvalidNote", err)
	}
	if err := s.AddMargin(ctx, me, book, 140, "beyond the end"); !errors.Is(err, ErrInvalidNote) {
		t.Errorf("anchor past 100%%: got %v, want ErrInvalidNote", err)
	}
	if err := s.AddVote(ctx, me, book, book); !errors.Is(err, ErrInvalidRanking) {
		t.Errorf("self-duel: got %v, want ErrInvalidRanking", err)
	}
	if err := s.OpenRound(ctx, book, "next tuesday"); !errors.Is(err, ErrInvalidRound) {
		t.Errorf("prose date: got %v, want ErrInvalidRound", err)
	}
}

func TestVerdictIsOneEvolvingDocument(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	for _, body := range []string{"first thoughts", "second thoughts", "final"} {
		if err := s.SaveVerdict(ctx, me, book, body); err != nil {
			t.Fatalf("save %q: %v", body, err)
		}
	}
	got, ok, err := s.MyVerdict(ctx, me, book)
	if err != nil || !ok {
		t.Fatalf("my verdict: %v ok=%v", err, ok)
	}
	if got.Body != "final" {
		t.Fatalf("verdict is %q, want the last one written", got.Body)
	}
}

// --- the vault ------------------------------------------------------------

// TestVaultStaysSealedUntilEverybodyIsDone is the load-bearing test in the
// repository. If it fails, the app has leaked somebody's private writing.
func TestVaultStaysSealedUntilEverybodyIsDone(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	book := books[0].ID
	// The viewer is the first member, who finishes early — so what this test
	// measures is purely the club-wide gate, not the viewer's own progress.
	viewer := members[0].ID

	for _, m := range members {
		if err := s.SaveVerdict(ctx, m.ID, book, "thoughts from "+m.Name); err != nil {
			t.Fatalf("verdict: %v", err)
		}
	}

	// Everybody but the last finishes.
	for _, m := range members[:len(members)-1] {
		if err := s.SetState(ctx, m.ID, book, StateFinished, UnitPages, 0); err != nil {
			t.Fatalf("finish: %v", err)
		}
		verdicts, err := s.Verdicts(ctx, book, viewer)
		if err != nil {
			t.Fatalf("verdicts: %v", err)
		}
		if len(verdicts) != 0 {
			t.Fatalf("after %s finished, the store handed back %d verdicts; "+
				"the gate is in the SQL and must hold until everybody is done", m.Name, len(verdicts))
		}
		if open, err := s.Unlocked(ctx, book); err != nil || open {
			t.Fatalf("Unlocked says %v while %d of %d are done", open, len(verdicts), len(members))
		}
	}

	// The last one.
	last := members[len(members)-1]
	if err := s.SetState(ctx, last.ID, book, StateFinished, UnitPages, 0); err != nil {
		t.Fatalf("finish: %v", err)
	}
	verdicts, err := s.Verdicts(ctx, book, viewer)
	if err != nil {
		t.Fatalf("verdicts: %v", err)
	}
	if len(verdicts) != len(members) {
		t.Fatalf("got %d verdicts once everybody finished, want %d", len(verdicts), len(members))
	}
	if open, err := s.Unlocked(ctx, book); err != nil || !open {
		t.Fatalf("Unlocked says %v once everybody is done", open)
	}
}

// TestAbandoningOpensTheVault guards the reason the 'abandoned' state exists at
// all. Without it one person giving up seals the discussion permanently.
func TestAbandoningOpensTheVault(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	book := books[0].ID
	viewer := members[1].ID

	for i, m := range members {
		if err := s.SaveVerdict(ctx, m.ID, book, "from "+m.Name); err != nil {
			t.Fatalf("verdict: %v", err)
		}
		state := StateFinished
		if i == 0 {
			state = StateAbandoned // one quitter
		}
		if err := s.SetState(ctx, m.ID, book, state, UnitPages, 0); err != nil {
			t.Fatalf("state: %v", err)
		}
	}

	verdicts, err := s.Verdicts(ctx, book, viewer)
	if err != nil {
		t.Fatalf("verdicts: %v", err)
	}
	if len(verdicts) != len(members) {
		t.Fatalf("a single abandonment kept the vault shut: got %d of %d verdicts",
			len(verdicts), len(members))
	}
}

// TestMyVerdictIsAlwaysMine — the seal is on everybody else's writing, not on
// your own draft, which you must be able to keep editing.
func TestMyVerdictIsAlwaysMine(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID
	viewer := me

	if err := s.SaveVerdict(ctx, me, book, "mine"); err != nil {
		t.Fatalf("save: %v", err)
	}
	if v, ok, err := s.MyVerdict(ctx, me, book); err != nil || !ok || v.Body != "mine" {
		t.Fatalf("own verdict unreadable while sealed: %q ok=%v err=%v", v.Body, ok, err)
	}
	if verdicts, err := s.Verdicts(ctx, book, viewer); err != nil || len(verdicts) != 0 {
		t.Fatalf("sealed book exposed %d verdicts", len(verdicts))
	}
}

// --- marginalia -----------------------------------------------------------

// TestMarginaliaAppearOnlyOncePassed is the other half of the spoiler
// guarantee: a note pinned at 40% of a book must be invisible at 39%.
func TestMarginaliaAppearOnlyOncePassed(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	author, reader, book := members[0].ID, members[1].ID, books[0].ID

	if err := s.AddMargin(ctx, author, book, 40, "the bit with the horse"); err != nil {
		t.Fatalf("add margin: %v", err)
	}

	if got, err := s.Margins(ctx, book, reader, 39.0); err != nil || len(got) != 0 {
		t.Fatalf("a note at 40%% was visible to a reader at 39%%: %d notes (err %v)", len(got), err)
	}
	if got, err := s.Margins(ctx, book, reader, 41.0); err != nil || len(got) != 1 {
		t.Fatalf("a note at 40%% was hidden from a reader at 41%%: %d notes (err %v)", len(got), err)
	}
	// Exactly at the anchor it shows: having read page 80 of 200 means having
	// read the line the note is about.
	if got, err := s.Margins(ctx, book, reader, 40.0); err != nil || len(got) != 1 {
		t.Fatalf("a note at 40%% was hidden from a reader at exactly 40%%: %d notes", len(got))
	}

	// The count of what is still ahead must never include your own notes, or
	// writing one would look like somebody else had.
	if n, err := s.HiddenMargins(ctx, book, reader, 0); err != nil || n != 1 {
		t.Fatalf("hidden count for the reader is %d, want 1 (err %v)", n, err)
	}
	if n, err := s.HiddenMargins(ctx, book, author, 0); err != nil || n != 0 {
		t.Fatalf("hidden count for the author is %d, want 0", n)
	}
}

func TestMyOwnMarginaliaAreAlwaysVisible(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	if err := s.AddMargin(ctx, me, book, 90, "near the end"); err != nil {
		t.Fatalf("add: %v", err)
	}
	// Written at 90% and the reader is back at 10% — their own note, so shown.
	got, err := s.Margins(ctx, book, me, 10.0)
	if err != nil || len(got) != 1 {
		t.Fatalf("own note hidden from its author: %d notes (err %v)", len(got), err)
	}
}

func TestLatestPageIsTheCurrentPosition(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	if page, err := s.LatestPage(ctx, me, book); err != nil || page != 0 {
		t.Fatalf("unread book reports page %d (err %v), want 0", page, err)
	}
	for _, p := range []int{10, 55, 120} {
		if err := s.LogProgress(ctx, me, book, p); err != nil {
			t.Fatalf("log %d: %v", p, err)
		}
	}
	if page, err := s.LatestPage(ctx, me, book); err != nil || page != 120 {
		t.Fatalf("latest page is %d, want 120", page)
	}
	// Readings are append-only: the series is what the pace chart draws, so an
	// update in place would flatten every line to a single point.
	readings, err := s.ProgressFor(ctx, book)
	if err != nil {
		t.Fatalf("progress: %v", err)
	}
	if len(readings) != 3 {
		t.Fatalf("kept %d readings, want all 3", len(readings))
	}
	for i := 1; i < len(readings); i++ {
		if readings[i].At.Before(readings[i-1].At) {
			t.Fatal("ProgressFor must return readings oldest first")
		}
	}
}

func TestRankingIsRewrittenWholesale(t *testing.T) {
	ctx := context.Background()
	s, members, _ := newTestStore(t)
	me := members[0].ID

	if err := s.SaveRanking(ctx, me, []int64{5, 3, 9}); err != nil {
		t.Fatalf("save: %v", err)
	}
	// A reorder that reuses every id is exactly the case an incremental
	// position shift would deadlock on against the unique index.
	if err := s.SaveRanking(ctx, me, []int64{9, 5, 3}); err != nil {
		t.Fatalf("reorder: %v", err)
	}
	got, err := s.Ranking(ctx, me)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	want := []int64{9, 5, 3}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ranking is %v, want %v", got, want)
		}
	}

	if err := s.SaveRanking(ctx, me, []int64{1, 1}); !errors.Is(err, ErrInvalidRanking) {
		t.Errorf("duplicate book in a ranking: got %v, want ErrInvalidRanking", err)
	}
}

func TestRoundLifecycle(t *testing.T) {
	ctx := context.Background()
	s, _, books := newTestStore(t)

	if _, ok, err := s.CurrentRound(ctx); err != nil || ok {
		t.Fatalf("a fresh club has a round: ok=%v err=%v", ok, err)
	}
	if err := s.OpenRound(ctx, books[0].ID, "2026-11-30"); err != nil {
		t.Fatalf("open: %v", err)
	}
	round, ok, err := s.CurrentRound(ctx)
	if err != nil || !ok {
		t.Fatalf("current: ok=%v err=%v", ok, err)
	}
	if round.BookID != books[0].ID {
		t.Fatalf("round is for book %d, want %d", round.BookID, books[0].ID)
	}
	if got := round.TargetOn.Format(dateFormat); got != "2026-11-30" {
		t.Fatalf("target is %s, want 2026-11-30", got)
	}
	if err := s.CloseRound(ctx, round.ID); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, ok, _ := s.CurrentRound(ctx); ok {
		t.Fatal("round still open after closing")
	}
	// Closing twice must not read as success — mustAffect turns zero rows into
	// an error precisely so a stale id cannot pass silently.
	if err := s.CloseRound(ctx, round.ID); err == nil {
		t.Error("closing an already-closed round reported success")
	}
}

// --- membership -----------------------------------------------------------

func TestSignupRejectsWhatItShould(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newTestStore(t)

	// Names are unique case-insensitively. Without that, "Leo" and "leo" are two
	// accounts that look identical in every list — and two votes in every vault.
	if _, err := s.CreateMember(ctx, "leo", "h"); !errors.Is(err, ErrNameTaken) {
		t.Errorf("lowercase duplicate: got %v, want ErrNameTaken", err)
	}
	if _, err := s.CreateMember(ctx, "  Leo  ", "h"); !errors.Is(err, ErrNameTaken) {
		t.Errorf("padded duplicate: got %v, want ErrNameTaken", err)
	}
	for _, bad := range []string{"", "   ", "Le\x00o", "a\nb", strings.Repeat("x", 41)} {
		if _, err := s.CreateMember(ctx, bad, "h"); !errors.Is(err, ErrInvalidMember) && !errors.Is(err, ErrNameTaken) {
			t.Errorf("name %q: got %v, want a rejection", bad, err)
		}
	}
	if m, err := s.CreateMember(ctx, "Nils", "h"); err != nil {
		t.Fatalf("a valid signup failed: %v", err)
	} else if !m.Active || m.Seq != 3 {
		t.Fatalf("new member: active=%v seq=%d, want active and seq 3", m.Active, m.Seq)
	}
}

// TestColoursAreNotRecycledWhenSomebodyLeaves — seq counts every member ever,
// so a departure does not hand their colour to the next person who joins.
func TestColoursAreNotRecycledWhenSomebodyLeaves(t *testing.T) {
	ctx := context.Background()
	s, members, _ := newTestStore(t)

	if err := s.Deactivate(ctx, members[1].ID); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	joined := join(t, s, "Nils")
	for _, m := range members {
		if m.ID != members[1].ID && m.ColourClass() == joined.ColourClass() {
			t.Fatalf("%s and the new member share colour %s", m.Name, joined.ColourClass())
		}
	}
}

func TestLeavingHidesAMemberEverywhere(t *testing.T) {
	ctx := context.Background()
	s, members, _ := newTestStore(t)
	gone := members[1]

	if err := s.Deactivate(ctx, gone.ID); err != nil {
		t.Fatalf("deactivate: %v", err)
	}

	if n, err := s.MemberCount(ctx); err != nil || n != len(members)-1 {
		t.Fatalf("member count is %d, want %d", n, len(members)-1)
	}
	list, err := s.Members(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list {
		if m.ID == gone.ID {
			t.Fatal("a departed member still appears in the club list")
		}
	}
	// And cannot sign back in. There is no admin to reactivate them, which is
	// stated in AGENTS.md along with the one-line SQL fix if they come back.
	if _, err := s.Member(ctx, gone.ID); err == nil {
		t.Error("a departed member still resolves by id, so their cookie still works")
	}
	if m, err := s.MemberByName(ctx, gone.Name); err != nil || m != nil {
		t.Error("a departed member can still be looked up for login")
	}
	// Leaving twice is not a success.
	if err := s.Deactivate(ctx, gone.ID); err == nil {
		t.Error("deactivating an already-departed member reported success")
	}
}

// TestANewMemberCannotReSealAnOpenBook is why the unlocks table exists.
//
// The live condition is "every active member is done". Somebody joining raises
// that denominator, so without latching the fact at the moment it became true, a
// new member would silently close a discussion the club had already had.
func TestANewMemberCannotReSealAnOpenBook(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	book := books[0].ID
	viewer := members[0].ID

	for _, m := range members {
		if err := s.SaveVerdict(ctx, m.ID, book, "from "+m.Name); err != nil {
			t.Fatal(err)
		}
		if err := s.SetState(ctx, m.ID, book, StateFinished, UnitPages, 0); err != nil {
			t.Fatal(err)
		}
	}
	if open, err := s.Unlocked(ctx, book); err != nil || !open {
		t.Fatalf("the book did not open: %v", err)
	}

	// Somebody joins the club afterwards.
	join(t, s, "Nils")

	open, err := s.Unlocked(ctx, book)
	if err != nil {
		t.Fatal(err)
	}
	if !open {
		t.Fatal("a new member re-sealed a book that had already opened")
	}
	verdicts, err := s.Verdicts(ctx, book, viewer)
	if err != nil {
		t.Fatal(err)
	}
	if len(verdicts) != len(members) {
		t.Fatalf("after a new member joined, %d of %d verdicts are visible; "+
			"the reveal already happened and cannot be taken back", len(verdicts), len(members))
	}
}

// TestANewMemberStillSealsBooksThatWereNotOpenYet — the latch must not leak
// backwards into books that had not finished opening.
func TestANewMemberStillSealsBooksThatWereNotOpenYet(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	book := books[1].ID
	viewer := members[0].ID

	// Everybody but one finishes, so it never opened.
	for _, m := range members[:len(members)-1] {
		if err := s.SaveVerdict(ctx, m.ID, book, "from "+m.Name); err != nil {
			t.Fatal(err)
		}
		if err := s.SetState(ctx, m.ID, book, StateFinished, UnitPages, 0); err != nil {
			t.Fatal(err)
		}
	}
	join(t, s, "Nils")

	if open, err := s.Unlocked(ctx, book); err != nil || open {
		t.Fatal("a book that never opened is reported as open")
	}
	if v, err := s.Verdicts(ctx, book, viewer); err != nil || len(v) != 0 {
		t.Fatalf("a book that never opened handed back %d verdicts", len(v))
	}
}

// TestLeavingReleasesTheBooksYouWereHoldingUp. Walking away must not seal every
// discussion you were the last holdout on — that is the exact failure the active
// flag exists to prevent, and reintroducing it at the moment somebody leaves
// would be perverse.
func TestLeavingReleasesTheBooksYouWereHoldingUp(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	book := books[0].ID
	holdout := members[len(members)-1]
	viewer := members[0].ID

	for _, m := range members {
		if err := s.SaveVerdict(ctx, m.ID, book, "from "+m.Name); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range members[:len(members)-1] {
		if err := s.SetState(ctx, m.ID, book, StateFinished, UnitPages, 0); err != nil {
			t.Fatal(err)
		}
	}
	if open, _ := s.Unlocked(ctx, book); open {
		t.Fatal("opened while somebody was still reading")
	}

	if err := s.Deactivate(ctx, holdout.ID); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if open, err := s.Unlocked(ctx, book); err != nil || !open {
		t.Fatal("the last holdout left and the book stayed sealed")
	}
	// Their verdict is still there. Leaving removes you from the count, not
	// from the record.
	verdicts, err := s.Verdicts(ctx, book, viewer)
	if err != nil {
		t.Fatal(err)
	}
	if len(verdicts) != len(members) {
		t.Fatalf("%d verdicts visible, want all %d including the one who left",
			len(verdicts), len(members))
	}
}

// TestADepartedMembersFinishDoesNotCountTowardsOpening — the gate counts active
// members on both sides of the comparison, so a stale row cannot inflate it.
func TestADepartedMembersFinishDoesNotCountTowardsOpening(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	book := books[0].ID
	viewer := members[1].ID

	// The one who leaves is the ONLY one who finished.
	if err := s.SetState(ctx, members[0].ID, book, StateFinished, UnitPages, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveVerdict(ctx, members[1].ID, book, "still reading, actually"); err != nil {
		t.Fatal(err)
	}
	if err := s.Deactivate(ctx, members[0].ID); err != nil {
		t.Fatal(err)
	}

	// Two active members remain, neither has finished.
	if open, err := s.Unlocked(ctx, book); err != nil || open {
		t.Fatal("a departed member's finished row opened the vault for everybody else")
	}
	if v, err := s.Verdicts(ctx, book, viewer); err != nil || len(v) != 0 {
		t.Fatalf("handed back %d verdicts with nobody active finished", len(v))
	}
}

// TestADepartedMembersRankingLeavesTheClubCanon.
//
// "Ours" is the canon of the club as it stands, and the taste matrix and the
// vault both already count active members only. A ranking left behind by
// somebody who has gone would quietly out-vote the people still here.
func TestADepartedMembersRankingLeavesTheClubCanon(t *testing.T) {
	ctx := context.Background()
	s, members, _ := newTestStore(t)

	for _, m := range members {
		if err := s.SaveRanking(ctx, m.ID, []int64{1, 2, 3}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.AllRankings(ctx); err != nil || len(got) != len(members) {
		t.Fatalf("got %d rankings, want %d", len(got), len(members))
	}

	if err := s.Deactivate(ctx, members[0].ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.AllRankings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(members)-1 {
		t.Fatalf("got %d rankings after one member left, want %d", len(got), len(members)-1)
	}
	if _, still := got[members[0].ID]; still {
		t.Fatal("a departed member's ranking still counts towards the club canon")
	}

	// Their writing, by contrast, stays exactly where it is.
	if err := s.SaveVerdict(ctx, members[0].ID, 1, "written while I was still here"); err != nil {
		t.Fatal(err)
	}
	for _, m := range members[1:] {
		if err := s.SetState(ctx, m.ID, 1, StateFinished, UnitPages, 0); err != nil {
			t.Fatal(err)
		}
	}
	verdicts, err := s.Verdicts(ctx, 1, members[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, v := range verdicts {
		if v.MemberID == members[0].ID {
			found = true
		}
	}
	if !found {
		t.Fatal("a departed member's verdict vanished; leaving removes your vote, not the record")
	}
}

// TestALateJoinerIsNotSpoiledByADiscussionTheyMissed is this club's real
// situation, and it was a live bug.
//
// Two friends start the club, both finish a book, and its verdicts open. Two
// more friends join a week later. The latch keeps the book open — the first two
// must not lose a discussion they already had — but the newcomers have not read
// it, and handing them the full discussion on arrival is the exact thing this
// app exists to prevent.
func TestALateJoinerIsNotSpoiledByADiscussionTheyMissed(t *testing.T) {
	ctx := context.Background()
	s, _, books := newTestStore(t)
	book := books[0].ID

	// Only the founders exist at first; clear the fixture's third member.
	founders, err := s.Members(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Deactivate(ctx, founders[2].ID); err != nil {
		t.Fatal(err)
	}
	leo, lara := founders[0].ID, founders[1].ID

	for _, m := range []int64{leo, lara} {
		if err := s.SaveVerdict(ctx, m, book, "what I thought of it"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetState(ctx, m, book, StateFinished, UnitPages, 0); err != nil {
			t.Fatal(err)
		}
	}

	// The founders can read each other.
	if v, err := s.Verdicts(ctx, book, leo); err != nil || len(v) != 2 {
		t.Fatalf("a founder sees %d verdicts, want 2", len(v))
	}

	// Two more join, having read nothing.
	// Not "Mia" — the fixture's deactivated third member still holds that name,
	// which is deliberate: their rankings and notes still hang off it.
	newcomer := join(t, s, "Tom")
	join(t, s, "Nils")

	// The book is still open — the founders' discussion is not taken back.
	if open, err := s.Unlocked(ctx, book); err != nil || !open {
		t.Fatal("the discussion re-sealed itself when the club grew")
	}
	if v, err := s.Verdicts(ctx, book, leo); err != nil || len(v) != 2 {
		t.Fatalf("a founder lost access to the discussion: %d verdicts", len(v))
	}

	// But the newcomer, who has not read it, sees nothing at all.
	v, err := s.Verdicts(ctx, book, newcomer.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 0 {
		t.Fatalf("a newcomer who has not read the book was handed %d verdicts", len(v))
	}

	// They start it — still nothing, because starting is not finishing.
	if err := s.SetState(ctx, newcomer.ID, book, StateReading, UnitPages, 160); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Verdicts(ctx, book, newcomer.ID); err != nil || len(v) != 0 {
		t.Fatalf("a newcomer part-way through was handed %d verdicts", len(v))
	}

	// They finish, and the discussion opens for them too.
	if err := s.SetState(ctx, newcomer.ID, book, StateFinished, UnitPages, 0); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Verdicts(ctx, book, newcomer.ID); err != nil || len(v) != 2 {
		t.Fatalf("after finishing, the newcomer sees %d verdicts, want 2", len(v))
	}
}

// TestGivingUpAlsoEarnsTheDiscussion — abandoning counts as done everywhere
// else, and it has to count here too, or somebody who bounced off a book can
// never find out what the others made of it.
func TestGivingUpAlsoEarnsTheDiscussion(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	book := books[0].ID

	for _, m := range members {
		if err := s.SaveVerdict(ctx, m.ID, book, "mine"); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range members[:len(members)-1] {
		if err := s.SetState(ctx, m.ID, book, StateFinished, UnitPages, 0); err != nil {
			t.Fatal(err)
		}
	}
	quitter := members[len(members)-1].ID
	if err := s.SetState(ctx, quitter, book, StateAbandoned, UnitPages, 0); err != nil {
		t.Fatal(err)
	}

	if v, err := s.Verdicts(ctx, book, quitter); err != nil || len(v) != len(members) {
		t.Fatalf("somebody who gave up sees %d verdicts, want %d", len(v), len(members))
	}
}

// --- counting in percent --------------------------------------------------

// TestPercentReadersNeedNoSpecialArithmetic.
//
// A Kindle reader is simply somebody whose edition is a hundred units long.
// Everything downstream already works in fractions of the way through, so the
// unit changes what is printed and nothing else.
func TestPercentReadersNeedNoSpecialArithmetic(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	if err := s.SetState(ctx, me, book, StateReading, UnitPercent, 0); err != nil {
		t.Fatal(err)
	}
	entry, ok, err := s.ShelfFor(ctx, me, book)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if !entry.TracksPercent() {
		t.Fatal("the entry does not report percent tracking")
	}
	if entry.EditionPages != 100 {
		t.Fatalf("a percent reader's scale is %d, want 100", entry.EditionPages)
	}

	if err := s.LogProgress(ctx, me, book, 47); err != nil {
		t.Fatal(err)
	}
	// 47 of 100 is 47% — the same function the page-counting readers use.
	if got := pctOf(47, entry.Pages(books[0].Pages)); got != 47 {
		t.Fatalf("47%% came out as %v", got)
	}

	// And a reading past the end is refused in their own terms.
	if err := s.LogProgress(ctx, me, book, 101); !errors.Is(err, ErrInvalidProgress) {
		t.Errorf("101%%: got %v, want ErrInvalidProgress", err)
	}
	if err := s.LogProgress(ctx, me, book, 100); err != nil {
		t.Errorf("100%% was refused: %v", err)
	}
}

// TestAMarginNoteCrossesBetweenPagesAndPercent — the whole point of storing a
// position rather than a page number.
func TestAMarginNoteCrossesBetweenPagesAndPercent(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	paper, kindle, book := members[0].ID, members[1].ID, books[0].ID

	// A paperback reader pins a note at page 120 of 300 — 40% in.
	if err := s.SetState(ctx, paper, book, StateReading, UnitPages, 300); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMargin(ctx, paper, book, pctOf(120, 300), "the bit with the horse"); err != nil {
		t.Fatal(err)
	}

	// The Kindle reader is at 39%: too early.
	if err := s.SetState(ctx, kindle, book, StateReading, UnitPercent, 0); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Margins(ctx, book, kindle, 39); err != nil || len(got) != 0 {
		t.Fatalf("a note at 40%% reached a reader at 39%%: %d notes", len(got))
	}
	// At 41% it arrives, anchored at 40 — which for them IS the percentage.
	got, err := s.Margins(ctx, book, kindle, 41)
	if err != nil || len(got) != 1 {
		t.Fatalf("a note at 40%% was hidden from a reader at 41%%: %d notes", len(got))
	}
	if math.Abs(got[0].AnchorPct-40) > 1e-9 {
		t.Fatalf("anchor is %v, want 40", got[0].AnchorPct)
	}
}

// TestSwitchingUnitMidBookRescalesWhatIsAlreadyLogged.
//
// Readings are raw numbers divided by the edition length at display time, so
// changing that length would reinterpret every past reading. Somebody will
// start a book on paper and finish it on a phone.
func TestSwitchingUnitMidBookRescalesWhatIsAlreadyLogged(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	if err := s.SetState(ctx, me, book, StateReading, UnitPages, 300); err != nil {
		t.Fatal(err)
	}
	if err := s.LogProgress(ctx, me, book, 150); err != nil { // halfway
		t.Fatal(err)
	}

	if err := s.SetState(ctx, me, book, StateReading, UnitPercent, 0); err != nil {
		t.Fatal(err)
	}
	page, err := s.LatestPage(ctx, me, book)
	if err != nil {
		t.Fatal(err)
	}
	if page != 50 {
		t.Fatalf("page 150 of 300 became %d after switching to percent, want 50", page)
	}

	// And back again, to a differently sized copy.
	if err := s.SetState(ctx, me, book, StateReading, UnitPages, 400); err != nil {
		t.Fatal(err)
	}
	if page, err = s.LatestPage(ctx, me, book); err != nil {
		t.Fatal(err)
	}
	if page != 200 {
		t.Fatalf("50%% became page %d of a 400-page copy, want 200", page)
	}

	// Never past the end, whatever the rounding.
	entry, _, err := s.ShelfFor(ctx, me, book)
	if err != nil {
		t.Fatal(err)
	}
	if page > entry.EditionPages {
		t.Fatalf("rescaling put the reader past the end: %d of %d", page, entry.EditionPages)
	}
}

func TestUnitIsValidatedAndDefaultsToPages(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	if err := s.SetState(ctx, me, book, StateReading, "vibes", 0); !errors.Is(err, ErrInvalidState) {
		t.Errorf("a nonsense unit: got %v, want ErrInvalidState", err)
	}
	// An empty unit on a new row means pages; on an existing row it leaves the
	// choice alone, so finishing a book does not silently un-Kindle it.
	if err := s.SetState(ctx, me, book, StateReading, "", 300); err != nil {
		t.Fatal(err)
	}
	if e, _, _ := s.ShelfFor(ctx, me, book); e.Unit != UnitPages {
		t.Fatalf("a new entry defaulted to %q, want pages", e.Unit)
	}
	if err := s.SetState(ctx, me, book, StateReading, UnitPercent, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, me, book, StateFinished, "", 0); err != nil {
		t.Fatal(err)
	}
	if e, _, _ := s.ShelfFor(ctx, me, book); e.Unit != UnitPercent {
		t.Fatalf("finishing reset the unit to %q", e.Unit)
	}
}

// TestLoggingAChapterMeansTheOneBeforeItIsFinished.
//
// A listener has chapter numbers and nothing else, and reports the chapter she
// is in — having just finished the one before it. So chapter n stands for the
// boundary BEFORE n, and the stored position runs 0 to N-1.
//
// A one either way is a whole chapter, which in the margins is a whole
// chapter of somebody else's spoilers arriving early.
func TestLoggingAChapterMeansTheOneBeforeItIsFinished(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	// A recording in 61 chapters.
	if err := s.SetState(ctx, me, book, StateReading, UnitChapters, 61); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ chapter, position int }{
		{1, 0},   // just started; nothing is behind her yet
		{12, 11}, // eleven chapters done
		{61, 60}, // in the last one, not through it
	} {
		if err := s.LogProgress(ctx, me, book, c.chapter); err != nil {
			t.Fatal(err)
		}
		got, err := s.LatestPage(ctx, me, book)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.position {
			t.Errorf("chapter %d stored position %d, want %d", c.chapter, got, c.position)
		}
	}

	entry, _, err := s.ShelfFor(ctx, me, book)
	if err != nil {
		t.Fatal(err)
	}
	// And a position reads back out as the chapter she typed.
	if n := entry.Reported(60); n != 61 {
		t.Errorf("position 60 reads back as chapter %d, want 61", n)
	}
	if pct := pctOf(11, entry.Pages(books[0].Pages)); pct < 17 || pct > 19 {
		t.Errorf("chapter 12 of 61 put her %.1f%% in, want about 18%%", pct)
	}
	// The last chapter is not the end of the book. Finishing says that.
	if pct := pctOf(60, entry.Pages(books[0].Pages)); pct >= 100 {
		t.Errorf("being in the last chapter read as %.1f%% through", pct)
	}
}

// TestCountingInChaptersNeedsTheNumberOfChapters.
//
// Every other unit has something sensible to fall back on — a percent reader is
// out of 100, a page reader out of the catalogue's length. A listener has
// neither, and inheriting the catalogue's page count would render "chapter 12
// of 480".
func TestCountingInChaptersNeedsTheNumberOfChapters(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	if err := s.SetState(ctx, me, book, StateReading, UnitChapters, 0); !errors.Is(err, ErrInvalidState) {
		t.Errorf("chapters without a chapter count: got %v, want ErrInvalidState", err)
	}
	if err := s.SetState(ctx, me, book, StateReading, UnitChapters, 61); err != nil {
		t.Fatal(err)
	}
	// Finishing sends no unit and no count, and must lose neither.
	if err := s.SetState(ctx, me, book, StateFinished, "", 0); err != nil {
		t.Fatal(err)
	}
	e, _, err := s.ShelfFor(ctx, me, book)
	if err != nil {
		t.Fatal(err)
	}
	if e.Unit != UnitChapters || e.EditionPages != 61 {
		t.Fatalf("finishing left unit=%q count=%d, want chapters and 61", e.Unit, e.EditionPages)
	}
}

func TestAChapterOutsideTheRecordingIsRefused(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	if err := s.SetState(ctx, me, book, StateReading, UnitChapters, 61); err != nil {
		t.Fatal(err)
	}
	if err := s.LogProgress(ctx, me, book, 62); !errors.Is(err, ErrInvalidProgress) {
		t.Errorf("chapter 62 of 61: got %v, want ErrInvalidProgress", err)
	}
	// There is no chapter 0 to be in — that is what not having started is.
	if err := s.LogProgress(ctx, me, book, 0); !errors.Is(err, ErrInvalidProgress) {
		t.Errorf("chapter 0: got %v, want ErrInvalidProgress", err)
	}
	// The last chapter is inside the recording, and must not be refused.
	if err := s.LogProgress(ctx, me, book, 61); err != nil {
		t.Errorf("chapter 61 of 61 was refused: %v", err)
	}
}

// TestTheEndOfABookSurvivesASwitchIntoChapters.
//
// A chapter position runs 0 to N-1, because reporting the last chapter means
// standing at its start. The rescale used to clamp to N like every other unit,
// so somebody on the last page of a paperback who switched to the audiobook was
// shown "chapter 62 of 61" — and the progress field came back holding a 62 that
// its own max attribute refuses, so she could not log anything at all until she
// switched unit again.
func TestTheEndOfABookSurvivesASwitchIntoChapters(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me := members[0].ID

	for _, c := range []struct {
		name  string
		unit  string
		scale int
		at    int
	}{
		{"the last page of a paperback", UnitPages, 480, 480},
		{"the end of a Kindle book", UnitPercent, 0, 100},
	} {
		book := books[0].ID
		if c.name != "the last page of a paperback" {
			book = books[1].ID
		}
		if err := s.SetState(ctx, me, book, StateReading, c.unit, c.scale); err != nil {
			t.Fatal(err)
		}
		if err := s.LogProgress(ctx, me, book, c.at); err != nil {
			t.Fatal(err)
		}
		if err := s.SetState(ctx, me, book, StateReading, UnitChapters, 61); err != nil {
			t.Fatal(err)
		}
		page, err := s.LatestPage(ctx, me, book)
		if err != nil {
			t.Fatal(err)
		}
		entry, _, err := s.ShelfFor(ctx, me, book)
		if err != nil {
			t.Fatal(err)
		}
		if got := entry.Reported(page); got > 61 {
			t.Errorf("%s became chapter %d of 61", c.name, got)
		}
		// And she must be able to log again without changing unit back.
		if err := s.LogProgress(ctx, me, book, entry.Reported(page)); err != nil {
			t.Errorf("%s: logging where the switch left her is refused: %v", c.name, err)
		}
	}
}

// TestSwitchingBetweenChaptersAndPagesRescalesWhatIsLogged is
// TestSwitchingUnitMidBookRescalesWhatIsAlreadyLogged for the third unit.
// Somebody will listen to half a book in the car and read the rest in bed.
func TestSwitchingBetweenChaptersAndPagesRescalesWhatIsLogged(t *testing.T) {
	ctx := context.Background()
	s, members, books := newTestStore(t)
	me, book := members[0].ID, books[0].ID

	// In chapter 31 of 61: thirty behind her, a shade under half the recording.
	if err := s.SetState(ctx, me, book, StateReading, UnitChapters, 61); err != nil {
		t.Fatal(err)
	}
	if err := s.LogProgress(ctx, me, book, 31); err != nil {
		t.Fatal(err)
	}

	// She picks up a 480-page paperback. 30/61 of it is page 236.
	if err := s.SetState(ctx, me, book, StateReading, UnitPages, 480); err != nil {
		t.Fatal(err)
	}
	page, err := s.LatestPage(ctx, me, book)
	if err != nil {
		t.Fatal(err)
	}
	if page != 236 {
		t.Fatalf("chapter 31 of 61 became page %d of 480, want 236", page)
	}

	// And back to the recording: the same chapter, not one either side of it.
	if err := s.SetState(ctx, me, book, StateReading, UnitChapters, 61); err != nil {
		t.Fatal(err)
	}
	if page, err = s.LatestPage(ctx, me, book); err != nil {
		t.Fatal(err)
	}
	entry, _, err := s.ShelfFor(ctx, me, book)
	if err != nil {
		t.Fatal(err)
	}
	if got := entry.Reported(page); got != 31 {
		t.Fatalf("the round trip through pages left her in chapter %d, want 31", got)
	}
}

// TestTheColumnMigrationRunsOnADatabaseThatPredatesIt.
//
// This app is live and holds reading history that cannot be recreated, so a new
// column has to reach an existing database. schema.sql cannot do it: every
// statement there is CREATE ... IF NOT EXISTS, which makes a new column a silent
// no-op.
func TestTheColumnMigrationRunsOnADatabaseThatPredatesIt(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")

	// Build a database the way it looked before the column existed.
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.ExecContext(ctx, `
		CREATE TABLE members (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE COLLATE NOCASE,
			password_hash TEXT NOT NULL, seq INTEGER NOT NULL,
			active INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL);
		CREATE TABLE books (id INTEGER PRIMARY KEY, rank INTEGER NOT NULL UNIQUE, title TEXT NOT NULL,
			author TEXT NOT NULL, year INTEGER NOT NULL, pages INTEGER NOT NULL);
		CREATE TABLE shelf (member_id INTEGER NOT NULL, book_id INTEGER NOT NULL,
			state TEXT NOT NULL, edition_pages INTEGER, started_at TEXT NOT NULL, finished_at TEXT,
			PRIMARY KEY (member_id, book_id));
		INSERT INTO members (id, name, password_hash, seq, created_at) VALUES (1, 'Leo', 'h', 0, '2026-01-01T00:00:00.000Z');
		INSERT INTO books (id, rank, title, author, year, pages) VALUES (1, 1, 'T', 'A', 1900, 200);
		INSERT INTO shelf (member_id, book_id, state, edition_pages, started_at)
			VALUES (1, 1, 'reading', 250, '2026-01-01T00:00:00.000Z');`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	store, err := Open(ctx, path, schemaSQL, booksJSON)
	if err != nil {
		t.Fatalf("opening a pre-migration database: %v", err)
	}
	defer store.Close()

	// The existing row survived, kept its page count, and got the default.
	entry, ok, err := store.ShelfFor(ctx, 1, 1)
	if err != nil || !ok {
		t.Fatalf("the existing shelf row is gone: %v", err)
	}
	if entry.EditionPages != 250 {
		t.Fatalf("edition_pages is %d, want the original 250", entry.EditionPages)
	}
	if entry.Unit != UnitPages {
		t.Fatalf("the migrated row has unit %q, want pages", entry.Unit)
	}

	// And running it again is a no-op rather than an error.
	store.Close()
	again, err := Open(ctx, path, schemaSQL, booksJSON)
	if err != nil {
		t.Fatalf("second open after migrating: %v", err)
	}
	again.Close()
}
