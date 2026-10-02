package main

import (
	"fmt"
	"math/rand"
	"testing"
)

// seq builds [1, 2, ... n] as book ids — a list already in "true" order, so a
// test can state the right answer directly.
func seq(n int) []int64 {
	out := make([]int64, n)
	for i := range out {
		out[i] = int64(i + 1)
	}
	return out
}

// place runs a whole insertion the way the handlers do: plan, answer, record,
// repeat. `better` is the reader's true, consistent opinion.
//
// Returns the settled position and how many questions it took.
func place(order []int64, book int64, better func(a, b int64) bool) (position, asked int) {
	winners := map[pairKey]int64{}
	for i := 0; ; i++ {
		ins := PlanInsertion(order, book, winners)
		if ins.Done() {
			return ins.Position, asked
		}
		if i > 64 {
			panic("insertion did not converge")
		}
		if better(book, ins.Opponent) {
			winners[key(book, ins.Opponent)] = book
		} else {
			winners[key(book, ins.Opponent)] = ins.Opponent
		}
		asked++
	}
}

// TestInsertionLandsExactlyWhereItBelongs sweeps every target position in a
// list, which is the only way to catch an off-by-one that happens to be right
// in the middle.
func TestInsertionLandsExactlyWhereItBelongs(t *testing.T) {
	for n := 0; n <= 40; n++ {
		order := seq(n)
		const newBook = int64(1000)

		for want := 1; want <= n+1; want++ {
			// The new book is better than everything from `want` onwards, and
			// worse than everything before it.
			better := func(a, b int64) bool {
				if a == newBook {
					return b >= int64(want)
				}
				return a < int64(want)
			}
			got, asked := place(order, newBook, better)
			if got != want {
				t.Fatalf("n=%d: landed at %d, want %d", n, got, want)
			}
			if limit := comparisonsFor(n); asked > limit {
				t.Fatalf("n=%d: took %d comparisons, more than the %d bound", n, asked, limit)
			}
		}
	}
}

func TestSixTapsPlaceTheSixtiethBook(t *testing.T) {
	// The claim made to the user on the shelf page. Worth asserting literally.
	if got := comparisonsFor(60); got != 6 {
		t.Fatalf("placing into a list of 60 needs %d comparisons, want 6", got)
	}
	if got := comparisonsFor(0); got != 0 {
		t.Fatalf("placing into an empty list needs %d comparisons, want 0", got)
	}
	if got := comparisonsFor(99); got != 7 {
		t.Fatalf("placing into a list of 99 needs %d comparisons, want 7", got)
	}
}

func TestFirstBookNeedsNoDuel(t *testing.T) {
	ins := PlanInsertion(nil, 42, nil)
	if !ins.Done() {
		t.Fatal("placing into an empty list asked a question")
	}
	if ins.Position != 1 {
		t.Fatalf("first book landed at %d, want 1", ins.Position)
	}
}

// TestInsertionResumesRatherThanRestarts is what makes the duel loop safe to
// abandon halfway. The state is the votes, so there is no session to lose.
func TestInsertionResumesRatherThanRestarts(t *testing.T) {
	order := seq(20)
	const newBook = int64(1000)
	want := 7
	better := func(a, b int64) bool {
		if a == newBook {
			return b >= int64(want)
		}
		return a < int64(want)
	}

	// Answer two questions, then walk away.
	winners := map[pairKey]int64{}
	var asked []int64
	for i := 0; i < 2; i++ {
		ins := PlanInsertion(order, newBook, winners)
		if ins.Done() {
			t.Fatal("settled too early to test a resume")
		}
		asked = append(asked, ins.Opponent)
		if better(newBook, ins.Opponent) {
			winners[key(newBook, ins.Opponent)] = newBook
		} else {
			winners[key(newBook, ins.Opponent)] = ins.Opponent
		}
	}

	// Come back later: the plan must not re-ask what was already answered.
	resumed := PlanInsertion(order, newBook, winners)
	if resumed.Asked != 2 {
		t.Fatalf("on resume the plan had replayed %d answers, want 2", resumed.Asked)
	}
	for _, already := range asked {
		if resumed.Opponent == already {
			t.Fatalf("resume re-asked about book %d", already)
		}
	}

	// Finishing from here must reach the same place as never stopping.
	for !resumed.Done() {
		if better(newBook, resumed.Opponent) {
			winners[key(newBook, resumed.Opponent)] = newBook
		} else {
			winners[key(newBook, resumed.Opponent)] = resumed.Opponent
		}
		resumed = PlanInsertion(order, newBook, winners)
	}
	if resumed.Position != want {
		t.Fatalf("resumed insertion landed at %d, want %d", resumed.Position, want)
	}
}

// TestBailingOutStillProducesAValidList — stopping mid-insertion inserts at the
// low end of the known bracket, which must be a real position.
func TestBailingOutStillProducesAValidList(t *testing.T) {
	order := seq(20)
	const newBook = int64(1000)

	winners := map[pairKey]int64{}
	ins := PlanInsertion(order, newBook, winners)
	winners[key(newBook, ins.Opponent)] = newBook // one answer, then stop

	partial := PlanInsertion(order, newBook, winners)
	got := InsertAt(order, newBook, partial.lo+1)

	if len(got) != len(order)+1 {
		t.Fatalf("bailing produced a list of %d, want %d", len(got), len(order)+1)
	}
	seen := map[int64]bool{}
	for _, id := range got {
		if seen[id] {
			t.Fatalf("book %d appears twice after a bail-out", id)
		}
		seen[id] = true
	}
	if indexOf(got, newBook) < 0 {
		t.Fatal("the book being placed is missing from the list")
	}
}

// TestAPlacedBookIsNeverAskedAboutItself.
//
// Revisiting /place/<id> after the book is already in the list used to walk the
// binary search down to the book itself, find no vote for a pair of one book,
// and offer the reader a choice between Dracula and Dracula. Worse, a settled
// re-plan would have called InsertAt and put it in the list twice.
func TestAPlacedBookIsNeverAskedAboutItself(t *testing.T) {
	order := []int64{4, 10, 20, 30}
	// Exactly the votes that placing book 4 at the top would have recorded.
	winners := map[pairKey]int64{
		key(4, 20): 4,
		key(4, 10): 4,
	}

	ins := PlanInsertion(order, 4, winners)
	if !ins.AlreadyPlaced {
		t.Fatal("a book already in the list was not reported as placed")
	}
	if ins.Opponent != 0 {
		t.Fatalf("offered a duel against book %d for an already-placed book", ins.Opponent)
	}
	if ins.Position != 1 {
		t.Fatalf("reported position %d, want its actual place, 1", ins.Position)
	}

	// Every position in the list, not just the first.
	for i, id := range order {
		got := PlanInsertion(order, id, winners)
		if !got.AlreadyPlaced || got.Position != i+1 {
			t.Fatalf("book %d at index %d: placed=%v position=%d", id, i, got.AlreadyPlaced, got.Position)
		}
	}
}

func TestInsertAtClampsRatherThanPanics(t *testing.T) {
	order := seq(3)
	for _, pos := range []int{-5, 0, 1, 4, 99} {
		got := InsertAt(order, 1000, pos)
		if len(got) != 4 || indexOf(got, 1000) < 0 {
			t.Fatalf("position %d produced %v", pos, got)
		}
	}
}

// TestLatestVoteWins is how somebody changes their mind: re-run the duel,
// answer the other way.
func TestLatestVoteWins(t *testing.T) {
	// Oldest first, as Store.Votes guarantees.
	winners := latestWinners([]Vote{
		{WinnerID: 1, LoserID: 2},
		{WinnerID: 2, LoserID: 1},
	})
	if got := winners[key(1, 2)]; got != 2 {
		t.Fatalf("pair resolved to %d, want the later vote's winner, 2", got)
	}
	// The pair key must not care which side each book was shown on.
	if key(1, 2) != key(2, 1) {
		t.Fatal("pairKey is not symmetric, so a reversed duel reads as a new question")
	}
}

// --- refinement -----------------------------------------------------------

// TestLiftMovesExactlyOneBook states the refinement invariant precisely: the
// winner moves, and every pair NOT involving the winner keeps its relative
// order. The winner's own relations to the books it jumped necessarily change —
// a list is a total order, so promoting past one rival promotes past everything
// in between.
func TestLiftMovesExactlyOneBook(t *testing.T) {
	order := []int64{10, 20, 30, 40, 50}
	got, moved := Lift(order, 50, 20)
	if !moved {
		t.Fatal("Lift reported no change")
	}
	want := []int64{10, 50, 20, 30, 40}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}

	// Everything except the winner kept its order.
	for _, a := range order {
		for _, b := range order {
			if a == 50 || b == 50 || a == b {
				continue
			}
			before := indexOf(order, a) < indexOf(order, b)
			after := indexOf(got, a) < indexOf(got, b)
			if before != after {
				t.Fatalf("relative order of %d and %d changed, and neither is the winner", a, b)
			}
		}
	}
}

func TestLiftIsANoOpWhenTheListAlreadyAgrees(t *testing.T) {
	order := []int64{10, 20, 30}
	got, moved := Lift(order, 10, 30)
	if moved {
		t.Fatal("Lift claimed to move a book that was already ahead")
	}
	for i := range order {
		if got[i] != order[i] {
			t.Fatalf("a no-op Lift changed the list: %v", got)
		}
	}

	// Unknown books cannot move anything.
	if _, moved := Lift(order, 999, 10); moved {
		t.Error("Lift moved an unranked winner")
	}
	if _, moved := Lift(order, 10, 999); moved {
		t.Error("Lift moved towards an unranked loser")
	}
}

func TestLiftToTheTop(t *testing.T) {
	order := []int64{10, 20, 30}
	got, moved := Lift(order, 30, 10)
	if !moved || got[0] != 30 {
		t.Fatalf("lifting the last book above the first gave %v", got)
	}
	if len(got) != 3 {
		t.Fatalf("list changed length: %v", got)
	}
}

// TestRefinementNeverLeaksTheCurrentOrder — if the better-ranked book were
// always shown first, every answer would be nudged towards the existing list
// and the ranking could never be falsified.
func TestRefinementNeverLeaksTheCurrentOrder(t *testing.T) {
	order := seq(10)
	rnd := rand.New(rand.NewSource(1))

	firstIsHigher, firstIsLower := 0, 0
	for i := 0; i < 400; i++ {
		a, b, ok := PickRefinement(order, map[pairKey]int64{}, rnd)
		if !ok {
			t.Fatal("no pair offered for a ten-book list")
		}
		if indexOf(order, a) < indexOf(order, b) {
			firstIsHigher++
		} else {
			firstIsLower++
		}
	}
	// Both orientations must be common. A 95/5 split would mean the shuffle is
	// not working.
	if firstIsHigher < 120 || firstIsLower < 120 {
		t.Fatalf("display order is biased: %d higher-first, %d lower-first", firstIsHigher, firstIsLower)
	}
}

func TestRefinementPrefersUncomparedNeighbours(t *testing.T) {
	order := seq(10)
	rnd := rand.New(rand.NewSource(7))

	// Settle every near pair but one, then check the remaining gap is found.
	winners := map[pairKey]int64{}
	for i := 0; i < len(order); i++ {
		for j := i + 1; j <= i+3 && j < len(order); j++ {
			if i == 4 && j == 5 {
				continue // the one deliberate gap
			}
			winners[key(order[i], order[j])] = order[i]
		}
	}
	for attempt := 0; attempt < 50; attempt++ {
		a, b, ok := PickRefinement(order, winners, rnd)
		if !ok {
			t.Fatal("no pair offered")
		}
		if key(a, b) == key(order[4], order[5]) {
			return // found the uncompared pair
		}
	}
	t.Fatal("never offered the only pair that had not been compared")
}

func TestRefinementNeedsTwoBooks(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	for _, order := range [][]int64{nil, {1}} {
		if _, _, ok := PickRefinement(order, nil, rnd); ok {
			t.Fatalf("offered a duel for %v", order)
		}
	}
}

// --- what needs placing ---------------------------------------------------

func TestUnplacedIsFinishedButUnrankedInReadingOrder(t *testing.T) {
	now := parseTS("2026-01-01T00:00:00.000Z")
	shelf := map[int64]ShelfEntry{
		1: {BookID: 1, State: StateFinished, FinishedAt: now.AddDate(0, 0, 3)},
		2: {BookID: 2, State: StateFinished, FinishedAt: now.AddDate(0, 0, 1)},
		3: {BookID: 3, State: StateReading},
		4: {BookID: 4, State: StateAbandoned, FinishedAt: now},
		5: {BookID: 5, State: StateFinished, FinishedAt: now.AddDate(0, 0, 2)},
	}
	got := Unplaced(shelf, []int64{1})

	// Book 1 is already ranked. 3 is still being read. 4 was abandoned, and you
	// cannot rank what you did not finish.
	want := []int64{2, 5}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v (oldest finish first)", got, want)
		}
	}
}

// --- the club aggregate ---------------------------------------------------

func testBooks(n int) []Book {
	out := make([]Book, n)
	for i := range out {
		out[i] = Book{
			ID: int64(i + 1), Rank: i + 1,
			Title: fmt.Sprintf("Book %d", i+1), Author: "A", Year: 1900, Pages: 300,
		}
	}
	return out
}

func TestClubIsTheAverageOfEveryonesPlacement(t *testing.T) {
	books := testBooks(4)
	// Two members agree book 2 is best, disagree about the rest.
	agreed, single := BuildClub(books, map[int64][]int64{
		1: {2, 1, 3},
		2: {2, 3, 1},
	})

	if len(single) != 0 {
		t.Fatalf("got %d single-reader books, want 0", len(single))
	}
	if len(agreed) != 3 {
		t.Fatalf("got %d agreed books, want 3", len(agreed))
	}
	if agreed[0].Book.ID != 2 {
		t.Fatalf("top of the club list is book %d, want 2", agreed[0].Book.ID)
	}
	if agreed[0].Readers != 2 {
		t.Fatalf("reader count is %d, want 2", agreed[0].Readers)
	}
	for i, e := range agreed {
		if e.Position != i+1 {
			t.Fatalf("entry %d claims position %d", i, e.Position)
		}
	}
}

// TestOneReaderIsNotACanon keeps a single opinion out of the club list, where it
// would otherwise sort against books several people actually agree on.
func TestOneReaderIsNotACanon(t *testing.T) {
	books := testBooks(5)
	agreed, single := BuildClub(books, map[int64][]int64{
		1: {1, 2, 4},
		2: {1, 2},
	})
	if len(agreed) != 2 {
		t.Fatalf("agreed list has %d entries, want 2 (books 1 and 2)", len(agreed))
	}
	if len(single) != 1 || single[0].Book.ID != 4 {
		t.Fatalf("single-reader list is %v, want just book 4", single)
	}
	for _, e := range agreed {
		if e.Book.ID == 4 {
			t.Fatal("a one-reader book reached the club list")
		}
	}
}

// TestNormalizingStopsProlificVotersDominating: a member who has ranked many
// books must not outweigh one who has ranked few.
func TestNormalizingStopsProlificVotersDominating(t *testing.T) {
	books := testBooks(30)

	// Member 1 has read 20 books and puts book 7 in the middle. Member 2 has
	// read 3 and puts book 7 first. The club should land it well above middle.
	long := make([]int64, 0, 20)
	for i := int64(1); i <= 20; i++ {
		long = append(long, i)
	}
	agreed, _ := BuildClub(books, map[int64][]int64{
		1: long,
		2: {7, 1, 2},
	})

	var pos7, of int
	for _, e := range agreed {
		of++
		if e.Book.ID == 7 {
			pos7 = e.Position
		}
	}
	if pos7 == 0 {
		t.Fatal("book 7 missing from the club list")
	}
	// Member 1 put it 7th of 20 (0.325), member 2 put it 1st of 3 (0.167);
	// the mean is 0.246, so it must sit near the top of the shared list.
	if pos7 > 3 {
		t.Fatalf("book 7 landed at %d of %d; a three-book list was outweighed by a twenty-book one", pos7, of)
	}
}

// TestASingleBookListIsUninformative — normalizing to the midpoint of a band is
// what stops a one-book ranking from asserting its entry is the best ever read.
func TestASingleBookListIsUninformative(t *testing.T) {
	if got := normalized(1, 1); got != 0.5 {
		t.Fatalf("a lone book normalizes to %v, want 0.5", got)
	}
	if normalized(1, 10) >= normalized(10, 10) {
		t.Fatal("normalized position must increase down a list")
	}
	for _, n := range []int{0, -1} {
		if got := normalized(1, n); got != 0.5 {
			t.Fatalf("normalized(1, %d) = %v, want a neutral 0.5", n, got)
		}
	}
}

// TestProjectedRankScalesToAHundred — being third of twelve is not being third
// of a hundred, and comparing the raw numbers to Penguin's would make every
// early finisher look wildly overrated.
func TestProjectedRankScalesToAHundred(t *testing.T) {
	if got := projectTo100(1, 10); got != 5 {
		t.Fatalf("first of ten projects to %d, want 5", got)
	}
	if got := projectTo100(10, 10); got != 95 {
		t.Fatalf("last of ten projects to %d, want 95", got)
	}
	if got := projectTo100(1, 1); got != 50 {
		t.Fatalf("the only book projects to %d, want a neutral 50", got)
	}
	for _, n := range []int{0, -3} {
		if got := projectTo100(1, n); got != 0 {
			t.Fatalf("projectTo100(1, %d) = %d, want 0", n, got)
		}
	}
	// Never outside 1..100, whatever it is handed.
	for n := 1; n <= 200; n++ {
		for p := 1; p <= n; p++ {
			if got := projectTo100(p, n); got < 1 || got > 100 {
				t.Fatalf("projectTo100(%d, %d) = %d, outside 1..100", p, n, got)
			}
		}
	}
}

func TestDeltaSignMeansWhatThePageSaysItMeans(t *testing.T) {
	// Book 100 is Penguin's last. Make it the club's clear favourite; the delta
	// must be strongly positive, which the page renders as "we rate it higher".
	books := testBooks(100)
	agreed, _ := BuildClub(books, map[int64][]int64{
		1: {100, 1, 2},
		2: {100, 2, 1},
	})
	var e ClubEntry
	for _, c := range agreed {
		if c.Book.ID == 100 {
			e = c
		}
	}
	if e.Book.ID != 100 {
		t.Fatal("book 100 missing")
	}
	if e.Delta <= 0 {
		t.Fatalf("delta is %d for a book Penguin ranked 100th and the club ranked 1st; want positive", e.Delta)
	}
	if e.Delta != e.Book.Rank-e.Projected {
		t.Fatalf("delta %d is not rank %d minus projected %d", e.Delta, e.Book.Rank, e.Projected)
	}
}

func TestClubIgnoresBooksNoLongerInTheCatalogue(t *testing.T) {
	// A ranking row for a deleted book must not panic or invent an entry.
	agreed, single := BuildClub(testBooks(2), map[int64][]int64{
		1: {1, 999},
		2: {1, 999},
	})
	for _, e := range append(agreed, single...) {
		if e.Book.ID == 999 {
			t.Fatal("club list includes a book that is not in the catalogue")
		}
	}
	if len(agreed) != 1 || agreed[0].Book.ID != 1 {
		t.Fatalf("agreed list is %v, want just book 1", agreed)
	}
}

func TestEmptyClubIsEmptyNotBroken(t *testing.T) {
	agreed, single := BuildClub(testBooks(5), map[int64][]int64{})
	if len(agreed) != 0 || len(single) != 0 {
		t.Fatalf("a club with no rankings produced %d + %d entries", len(agreed), len(single))
	}
}
