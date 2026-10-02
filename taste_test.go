package main

import (
	"math"
	"testing"
)

func closeTo(t *testing.T, got, want float64, what string) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

func TestSpearmanPerfectAgreementAndInversion(t *testing.T) {
	order := []int64{1, 2, 3, 4, 5}

	rho, common, ok := Spearman(order, order)
	if !ok || common != 5 {
		t.Fatalf("identical lists: ok=%v common=%d", ok, common)
	}
	closeTo(t, rho, 1, "rho for identical lists")

	reversed := []int64{5, 4, 3, 2, 1}
	rho, common, ok = Spearman(order, reversed)
	if !ok || common != 5 {
		t.Fatalf("reversed lists: ok=%v common=%d", ok, common)
	}
	closeTo(t, rho, -1, "rho for reversed lists")
}

// TestSpearmanAgainstAHandComputedValue — one worked example, so a refactor that
// quietly changes the formula is caught rather than merely still returning
// something between -1 and 1.
//
//	A: 1 2 3 4 5     B: 1 2 3 5 4
//	the last two swapped, so sum d^2 = 2
//	rho = 1 - (6*2)/(5*(25-1)) = 1 - 12/120 = 0.9
func TestSpearmanAgainstAHandComputedValue(t *testing.T) {
	rho, common, ok := Spearman([]int64{1, 2, 3, 4, 5}, []int64{1, 2, 3, 5, 4})
	if !ok || common != 5 {
		t.Fatalf("ok=%v common=%d", ok, common)
	}
	closeTo(t, rho, 0.9, "rho")
}

// TestSpearmanJudgesOnlyTheOverlap is the point of re-ranking within the shared
// set. Reading different amounts must not register as disagreement.
func TestSpearmanJudgesOnlyTheOverlap(t *testing.T) {
	// A has read ten; B has read the last five, in exactly the opposite order.
	// Within the overlap that is a perfect inversion, and nothing else counts.
	a := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	b := []int64{10, 9, 8, 7, 6}

	rho, common, ok := Spearman(a, b)
	if !ok {
		t.Fatalf("ok=%v with %d common books", ok, common)
	}
	if common != 5 {
		t.Fatalf("common = %d, want 5", common)
	}
	closeTo(t, rho, -1, "rho over the overlap")

	// And the same five books in the same order is perfect agreement, even
	// though A ranked five others around them.
	rho, _, _ = Spearman(a, []int64{6, 7, 8, 9, 10})
	closeTo(t, rho, 1, "rho for an agreeing subset")
}

func TestSpearmanIsSuppressedOnThinEvidence(t *testing.T) {
	a := []int64{1, 2, 3, 4, 5}

	// No overlap at all.
	if _, common, ok := Spearman(a, []int64{90, 91}); ok || common != 0 {
		t.Fatalf("disjoint lists: ok=%v common=%d", ok, common)
	}
	// Below the threshold the number exists but must not be shown: agreeing
	// about four books is not evidence of shared taste.
	for n := 1; n < minCommon; n++ {
		if _, common, ok := Spearman(a, a[:n]); ok {
			t.Fatalf("%d common books reported as shown", common)
		}
	}
	if _, _, ok := Spearman(a, a[:minCommon]); !ok {
		t.Fatalf("%d common books should be enough", minCommon)
	}
	// Must not divide by zero on the degenerate sizes.
	for _, pair := range [][2][]int64{{nil, nil}, {a, nil}, {a, a[:1]}} {
		if rho, _, _ := Spearman(pair[0], pair[1]); math.IsNaN(rho) || math.IsInf(rho, 0) {
			t.Fatalf("rho is %v for a degenerate pair", rho)
		}
	}
}

func TestAgreementsCoverEveryPairAndSortSensibly(t *testing.T) {
	members := []Member{{ID: 1, Name: "Leo"}, {ID: 2, Name: "Ben"}, {ID: 3, Name: "Mia"}}

	identical := []int64{1, 2, 3, 4, 5, 6}
	reversed := []int64{6, 5, 4, 3, 2, 1}
	got := Agreements(members, map[int64][]int64{
		1: identical,
		2: identical,
		3: reversed,
	})

	if len(got) != 3 { // 3 choose 2
		t.Fatalf("got %d pairs for 3 members, want 3", len(got))
	}
	// Leo and Ben agree perfectly, so they must be first.
	if got[0].Rho <= got[len(got)-1].Rho {
		t.Fatalf("pairs are not sorted most-alike first: %v then %v", got[0].Rho, got[len(got)-1].Rho)
	}
	closeTo(t, got[0].Rho, 1, "the agreeing pair")

	// Other() lets a row render as "you and X" without the template comparing.
	for _, a := range got {
		if other := a.Other(1); other != nil && other.ID == 1 {
			t.Fatal("Other returned the member it was asked to exclude")
		}
	}
	if mine := Involving(got, 1); len(mine) != 2 {
		t.Fatalf("Involving(Leo) returned %d rows, want 2", len(mine))
	}
	if mine := Involving(got, 99); len(mine) != 0 {
		t.Fatalf("Involving(stranger) returned %d rows", len(mine))
	}
}

// TestUnshownPairsSortLast — a pair with three books in common has a noisy
// coefficient that would otherwise top the list.
func TestUnshownPairsSortLast(t *testing.T) {
	members := []Member{{ID: 1, Name: "Leo"}, {ID: 2, Name: "Ben"}, {ID: 3, Name: "Mia"}}
	got := Agreements(members, map[int64][]int64{
		1: {1, 2, 3, 4, 5, 6},
		2: {6, 5, 4, 3, 2, 1}, // disagrees, but on real evidence
		3: {1, 2, 3},          // agrees perfectly, on almost none
	})
	last := got[len(got)-1]
	if last.Shown {
		t.Fatalf("the last pair is shown; thin-evidence pairs must sort to the bottom")
	}
	if got[0].Shown != true {
		t.Fatal("a well-evidenced pair did not sort above a thin one")
	}
	if last.Label() != "not enough overlap yet" {
		t.Fatalf("label for a thin pair is %q", last.Label())
	}
}

func TestDivisiveAndUnanimous(t *testing.T) {
	books := testBooks(4)
	// Book 1: both put it first — unanimous.
	// Book 4: one puts it second, the other last — divisive.
	agreed, _ := BuildClub(books, map[int64][]int64{
		1: {1, 4, 2, 3},
		2: {1, 2, 3, 4},
	})

	divisive := Divisive(agreed, 2)
	if len(divisive) == 0 {
		t.Fatal("no divisive books found")
	}
	if divisive[0].Book.ID != 4 {
		t.Fatalf("most divisive is book %d, want 4", divisive[0].Book.ID)
	}
	// The extremes are the interesting fact, so they must be carried.
	if divisive[0].Best.Position >= divisive[0].Worst.Position {
		t.Fatalf("best position %d is not above worst %d",
			divisive[0].Best.Position, divisive[0].Worst.Position)
	}

	unanimous := Unanimous(agreed, 2)
	if len(unanimous) == 0 {
		t.Fatal("no unanimous books found")
	}
	if unanimous[0].Book.ID != 1 {
		t.Fatalf("most unanimous is book %d, want 1", unanimous[0].Book.ID)
	}
	if unanimous[0].Spread != 0 {
		t.Fatalf("a book both put first has spread %v, want 0", unanimous[0].Spread)
	}
}

func TestOneReaderBooksCannotBeDivisive(t *testing.T) {
	// Spread is meaningless with a single opinion, and a book nobody disagrees
	// about because nobody else read it is not a story.
	single := []ClubEntry{{Book: testBooks(1)[0], Readers: 1, Spread: 0.9}}
	if got := Divisive(single, 5); len(got) != 0 {
		t.Fatalf("a one-reader book was called divisive")
	}
	if got := Unanimous(single, 5); len(got) != 0 {
		t.Fatalf("a one-reader book was called unanimous")
	}
}

// TestRisersAndFallersDropTheBooksNobodyArguesAbout — agreeing with Penguin is
// not interesting, so a zero delta belongs on neither list.
func TestRisersAndFallersDropTheBooksNobodyArguesAbout(t *testing.T) {
	entries := []ClubEntry{
		{Book: Book{ID: 1, Rank: 90}, Readers: 2, Delta: 60, Projected: 30},
		{Book: Book{ID: 2, Rank: 50}, Readers: 2, Delta: 0, Projected: 50},
		{Book: Book{ID: 3, Rank: 5}, Readers: 2, Delta: -70, Projected: 75},
	}

	risers := Risers(entries, 5)
	if len(risers) != 1 || risers[0].Book.ID != 1 {
		t.Fatalf("risers = %v, want just book 1", ids(risers))
	}
	fallers := Fallers(entries, 5)
	if len(fallers) != 1 || fallers[0].Book.ID != 3 {
		t.Fatalf("fallers = %v, want just book 3", ids(fallers))
	}
	// The limit is respected and does not slice past the end.
	if got := Risers(entries, 0); len(got) != 1 {
		t.Fatalf("a zero limit returned %d rows, want all of them", len(got))
	}
	if got := Fallers(nil, 5); len(got) != 0 {
		t.Fatal("Fallers(nil) returned rows")
	}
}

func ids(entries []ClubEntry) []int64 {
	out := make([]int64, len(entries))
	for i, e := range entries {
		out[i] = e.Book.ID
	}
	return out
}

func TestAgreementLabelsCoverTheWholeRange(t *testing.T) {
	// Every band must produce a sentence; a gap would render an empty cell.
	for _, rho := range []float64{-1, -0.7, -0.3, 0, 0.3, 0.6, 0.9, 1} {
		a := Agreement{Rho: rho, Shown: true, Common: 10}
		if a.Label() == "" {
			t.Fatalf("no label for rho = %v", rho)
		}
	}
}
