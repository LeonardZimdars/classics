package main

import (
	"math"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)

func daysAgo(n int) time.Time { return testNow.AddDate(0, 0, -n) }

// pagedBooks makes n books of a known length, so projection arithmetic can be
// checked by hand.
func pagedBooks(n, pages int) []Book {
	out := make([]Book, n)
	for i := range out {
		out[i] = Book{ID: int64(i + 1), Rank: i + 1, Title: "B", Author: "A", Year: 1900, Pages: pages}
	}
	return out
}

// TestProjectionArithmetic works a case out longhand.
//
// Three 300-page books, two members. They finished the first together, having
// started ten days ago. So 300 pages in 10 days is 30 a day, 600 pages remain,
// and that is 20 more days.
func TestProjectionArithmetic(t *testing.T) {
	books := pagedBooks(3, 300)
	shelf := []ShelfEntry{
		{MemberID: 1, BookID: 1, State: StateFinished, StartedAt: daysAgo(10), FinishedAt: daysAgo(2)},
		{MemberID: 2, BookID: 1, State: StateFinished, StartedAt: daysAgo(9), FinishedAt: daysAgo(1)},
		{MemberID: 1, BookID: 2, State: StateReading, StartedAt: daysAgo(1)},
	}

	p := Project(books, shelf, nil, 2, testNow)
	if !p.Valid {
		t.Fatalf("no projection: %q", p.Reason)
	}
	if p.BooksDone != 1 || p.BooksLeft != 2 {
		t.Fatalf("books done/left = %d/%d, want 1/2", p.BooksDone, p.BooksLeft)
	}
	if p.PagesDone != 300 || p.PagesLeft != 600 {
		t.Fatalf("pages done/left = %d/%d, want 300/600", p.PagesDone, p.PagesLeft)
	}
	if math.Abs(p.PagesPerDay-30) > 1e-9 {
		t.Fatalf("pace is %v pages a day, want 30", p.PagesPerDay)
	}

	wantETA := testNow.AddDate(0, 0, 20)
	if diff := p.ETA.Sub(wantETA); diff > time.Hour || diff < -time.Hour {
		t.Fatalf("ETA is %s, want about %s", p.ETA.Format(dateFormat), wantETA.Format(dateFormat))
	}
}

// TestOnePersonRacingAheadDoesNotMoveTheClub — a book counts only when everybody
// is done with it, the same gate that opens the vault.
func TestOnePersonRacingAheadDoesNotMoveTheClub(t *testing.T) {
	books := pagedBooks(3, 300)
	shelf := []ShelfEntry{
		{MemberID: 1, BookID: 1, State: StateFinished, StartedAt: daysAgo(10), FinishedAt: daysAgo(5)},
		{MemberID: 1, BookID: 2, State: StateFinished, StartedAt: daysAgo(5), FinishedAt: daysAgo(1)},
		{MemberID: 2, BookID: 1, State: StateReading, StartedAt: daysAgo(10)},
	}
	p := Project(books, shelf, nil, 2, testNow)
	if p.Valid {
		t.Fatalf("projected from one member's reading alone: %d books done", p.BooksDone)
	}
	if p.BooksDone != 0 {
		t.Fatalf("counted %d books done when the second member has finished none", p.BooksDone)
	}
	if !strings.Contains(p.Reason, "finish one together") {
		t.Fatalf("reason is %q; it should explain what is missing", p.Reason)
	}
}

func TestAbandoningCountsTowardsTheProjection(t *testing.T) {
	// Same gate as the vault: a book everybody has either finished or given up
	// on is done with, and the club has moved past it.
	books := pagedBooks(2, 300)
	shelf := []ShelfEntry{
		{MemberID: 1, BookID: 1, State: StateFinished, StartedAt: daysAgo(10), FinishedAt: daysAgo(2)},
		{MemberID: 2, BookID: 1, State: StateAbandoned, StartedAt: daysAgo(10), FinishedAt: daysAgo(3)},
	}
	p := Project(books, shelf, nil, 2, testNow)
	if p.BooksDone != 1 {
		t.Fatalf("books done = %d, want 1 (one finished, one gave up)", p.BooksDone)
	}
	if !p.Valid {
		t.Fatalf("no projection: %q", p.Reason)
	}
}

func TestProjectionRefusesRatherThanGuessWildly(t *testing.T) {
	books := pagedBooks(3, 300)
	done := func(bookID int64, started, finished time.Time) []ShelfEntry {
		return []ShelfEntry{
			{MemberID: 1, BookID: bookID, State: StateFinished, StartedAt: started, FinishedAt: finished},
			{MemberID: 2, BookID: bookID, State: StateFinished, StartedAt: started, FinishedAt: finished},
		}
	}

	cases := []struct {
		name      string
		books     []Book
		shelf     []ShelfEntry
		members   int
		wantInRsn string
	}{
		{"nothing read", books, nil, 2, "finish one together"},
		{"no members", books, nil, 0, "no members"},
		{
			// Finishing a book on day one would otherwise project the whole
			// hundred inside a fortnight.
			name: "finished today", books: books, members: 2,
			shelf:     done(1, testNow.Add(-2*time.Hour), testNow.Add(-time.Hour)),
			wantInRsn: "too early",
		},
		{
			name: "all hundred read", books: pagedBooks(1, 300), members: 2,
			shelf:     done(1, daysAgo(10), daysAgo(1)),
			wantInRsn: "Go outside",
		},
	}

	for _, tc := range cases {
		p := Project(tc.books, tc.shelf, nil, tc.members, testNow)
		if p.Valid {
			t.Errorf("%s: produced a projection anyway", tc.name)
			continue
		}
		if !strings.Contains(p.Reason, tc.wantInRsn) {
			t.Errorf("%s: reason is %q, want something containing %q", tc.name, p.Reason, tc.wantInRsn)
		}
		if p.Reason == "" {
			t.Errorf("%s: no reason given, so the page has nothing to show", tc.name)
		}
	}
}

// TestGlacialPaceIsASentenceNotTheYear847000.
func TestGlacialPaceIsASentenceNotTheYear847000(t *testing.T) {
	// One very short book finished over a decade, with a hundred long ones left.
	books := append(pagedBooks(1, 2), pagedBooks(100, 1000)[1:]...)
	shelf := []ShelfEntry{
		{MemberID: 1, BookID: 1, State: StateFinished, StartedAt: daysAgo(4000), FinishedAt: daysAgo(1)},
		{MemberID: 2, BookID: 1, State: StateFinished, StartedAt: daysAgo(4000), FinishedAt: daysAgo(1)},
	}
	p := Project(books, shelf, nil, 2, testNow)
	if p.Valid {
		t.Fatalf("projected a date %s for a pace of %v pages a day",
			p.ETA.Format(dateFormat), p.PagesPerDay)
	}
	if !strings.Contains(p.Reason, "lifetime") {
		t.Fatalf("reason is %q", p.Reason)
	}
}

func TestConfidenceHedgesOnThinEvidence(t *testing.T) {
	for _, tc := range []struct {
		done int
		want string
	}{{1, "a guess"}, {3, "loosely"}, {9, "9 books"}} {
		p := Projection{Valid: true, BooksDone: tc.done}
		if got := p.Confidence(); !strings.Contains(got, tc.want) {
			t.Errorf("%d books done: confidence is %q, want something containing %q", tc.done, got, tc.want)
		}
	}
	if got := (Projection{}).Confidence(); got != "" {
		t.Errorf("an invalid projection claims confidence %q", got)
	}
}

// --- the pace lines -------------------------------------------------------

func TestPaceIsComparableAcrossEditions(t *testing.T) {
	members := []Member{{ID: 1, Name: "Leo", Seq: 0}, {ID: 2, Name: "Ben", Seq: 1}}
	book := Book{ID: 1, Rank: 1, Title: "Dracula", Author: "Stoker", Year: 1897, Pages: 400}

	// Same place in the book, wildly different page numbers.
	shelf := []ShelfEntry{
		{MemberID: 1, BookID: 1, State: StateReading, EditionPages: 200, StartedAt: daysAgo(5)},
		{MemberID: 2, BookID: 1, State: StateReading, EditionPages: 600, StartedAt: daysAgo(5)},
	}
	readings := []Reading{
		{MemberID: 1, BookID: 1, Page: 100, At: daysAgo(1)},
		{MemberID: 2, BookID: 1, Page: 300, At: daysAgo(1)},
	}

	series := BuildPace(members, book, shelf, readings, testNow)
	if len(series) != 2 {
		t.Fatalf("got %d lines, want 2", len(series))
	}
	for _, s := range series {
		if math.Abs(s.Current-50) > 1e-9 {
			t.Fatalf("%s is at %v%%, want 50 — page numbers must normalise to the edition",
				s.Member.Name, s.Current)
		}
	}
	// Each member keeps their own edition length for display.
	if series[0].Pages != 200 || series[1].Pages != 600 {
		t.Fatalf("edition lengths are %d and %d", series[0].Pages, series[1].Pages)
	}
}

func TestPaceStartsAtZeroSoASingleReadingStillDrawsALine(t *testing.T) {
	members := []Member{{ID: 1, Name: "Leo"}}
	book := Book{ID: 1, Pages: 300}
	shelf := []ShelfEntry{{MemberID: 1, BookID: 1, State: StateReading, StartedAt: daysAgo(3)}}
	readings := []Reading{{MemberID: 1, BookID: 1, Page: 60, At: daysAgo(1)}}

	series := BuildPace(members, book, shelf, readings, testNow)
	if len(series) != 1 {
		t.Fatalf("got %d lines", len(series))
	}
	if len(series[0].Points) != 2 {
		t.Fatalf("got %d points, want 2 — the start anchor plus the reading", len(series[0].Points))
	}
	if series[0].Points[0].Pct != 0 {
		t.Fatalf("first point is at %v%%, want 0", series[0].Points[0].Pct)
	}
}

func TestFinishingIsAHundredPercentWhateverTheLastPageSaid(t *testing.T) {
	// People stop logging near the end, so the last reading is rarely the last
	// page. Finishing is finishing.
	members := []Member{{ID: 1, Name: "Leo"}}
	book := Book{ID: 1, Pages: 300}
	shelf := []ShelfEntry{{
		MemberID: 1, BookID: 1, State: StateFinished,
		StartedAt: daysAgo(5), FinishedAt: daysAgo(1),
	}}
	readings := []Reading{{MemberID: 1, BookID: 1, Page: 210, At: daysAgo(2)}}

	series := BuildPace(members, book, shelf, readings, testNow)
	if series[0].Current != 100 {
		t.Fatalf("a finished book sits at %v%%, want 100", series[0].Current)
	}
	last := series[0].Points[len(series[0].Points)-1]
	if last.Pct != 100 {
		t.Fatalf("the line ends at %v%%, want 100", last.Pct)
	}
}

func TestUnopenedBooksDrawNoLine(t *testing.T) {
	members := []Member{{ID: 1, Name: "Leo"}, {ID: 2, Name: "Ben"}}
	book := Book{ID: 1, Pages: 300}
	shelf := []ShelfEntry{{MemberID: 1, BookID: 1, State: StateReading, StartedAt: daysAgo(2)}}

	series := BuildPace(members, book, shelf, nil, testNow)
	if len(series) != 1 {
		t.Fatalf("got %d lines, want 1 — a member who has not started has no line", len(series))
	}
	if series[0].Member.ID != 1 {
		t.Fatalf("the line belongs to member %d", series[0].Member.ID)
	}
}

func TestPctOfIsClampedAndSafe(t *testing.T) {
	if got := pctOf(100, 0); got != 0 {
		t.Fatalf("pctOf with a zero-length edition = %v, want 0", got)
	}
	if got := pctOf(500, 300); got != 100 {
		t.Fatalf("reading past the end = %v, want 100", got)
	}
	if got := pctOf(-5, 300); got != 0 {
		t.Fatalf("a negative page = %v, want 0", got)
	}
}

func TestDaysLate(t *testing.T) {
	r := RoundStatus{Target: daysAgo(3)}
	if got := r.DaysLate(testNow); got != 3 {
		t.Fatalf("three days past target reads as %d", got)
	}
	r = RoundStatus{Target: testNow.AddDate(0, 0, 5)}
	if got := r.DaysLate(testNow); got != -5 {
		t.Fatalf("five days before target reads as %d, want -5", got)
	}
}

// --- the chart ------------------------------------------------------------

func TestChartPathsAreNeverBroken(t *testing.T) {
	members := []Member{{ID: 1, Name: "Leo", Seq: 0}, {ID: 2, Name: "Ben", Seq: 1}}
	book := Book{ID: 1, Rank: 1, Title: "Dracula", Author: "Stoker", Year: 1897, Pages: 400}
	shelf := []ShelfEntry{
		{MemberID: 1, BookID: 1, State: StateReading, EditionPages: 400, StartedAt: daysAgo(6)},
		{MemberID: 2, BookID: 1, State: StateAbandoned, EditionPages: 400, StartedAt: daysAgo(6), FinishedAt: daysAgo(2)},
	}
	readings := []Reading{
		{MemberID: 1, BookID: 1, Page: 100, At: daysAgo(4)},
		{MemberID: 1, BookID: 1, Page: 260, At: daysAgo(1)},
		{MemberID: 2, BookID: 1, Page: 40, At: daysAgo(5)},
	}

	series := BuildPace(members, book, shelf, readings, testNow)
	c := NewPaceChart(book, series, testNow.AddDate(0, 0, 4), testNow, time.UTC)

	if len(c.Lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(c.Lines))
	}
	for _, l := range c.Lines {
		// A single NaN in `d` makes the browser discard the whole path with no
		// console error — a silently missing line.
		if strings.Contains(l.D, "NaN") || strings.Contains(l.D, "Inf") {
			t.Fatalf("path contains a non-finite number: %q", l.D)
		}
		if l.D == "" {
			t.Fatal("an empty path was kept as a line")
		}
		if !strings.HasPrefix(l.D, "M") {
			t.Fatalf("path does not start with a move: %q", l.D)
		}
	}
	// The abandoned reader is marked, so a quitter does not read as a staller.
	if !c.Lines[1].Abandoned {
		t.Error("the abandoned line is not flagged")
	}

	// Every drawn coordinate must sit inside the plot area.
	for _, tick := range append(c.YTicks, c.XTicks...) {
		if tick.LabelAt < 0 || tick.LabelAt > c.W+1 {
			t.Fatalf("a tick label sits at %v, outside the viewBox", tick.LabelAt)
		}
	}
	if c.NowX < c.X0 || c.NowX > c.X1 {
		t.Fatalf("the now marker is at %v, outside [%v, %v]", c.NowX, c.X0, c.X1)
	}
}

func TestChartSurvivesAnEmptyRound(t *testing.T) {
	// The round page renders the moment a round is set, before anybody has
	// logged a page. A divide-by-zero window here would be a 500 on day one.
	c := NewPaceChart(Book{ID: 1, Title: "x", Pages: 300}, nil, testNow.AddDate(0, 0, 7), testNow, time.UTC)
	if c == nil {
		t.Fatal("nil chart")
	}
	if len(c.Lines) != 0 {
		t.Fatalf("got %d lines for an empty round", len(c.Lines))
	}
	if math.IsNaN(c.NowX) || math.IsInf(c.NowX, 0) {
		t.Fatalf("now marker is %v", c.NowX)
	}
	for _, tick := range c.YTicks {
		if math.IsNaN(tick.Pos) {
			t.Fatal("a gridline is at NaN")
		}
	}
}

func TestPathDRefusesTooFewPoints(t *testing.T) {
	if got := pathD(nil); got != "" {
		t.Fatalf("pathD(nil) = %q", got)
	}
	if got := pathD([]Point{{X: 1, Y: 2}}); got != "" {
		t.Fatalf("a one-point path = %q, want empty", got)
	}
	// Non-finite points are dropped, and dropping enough of them empties the
	// path rather than emitting a broken one.
	nan := math.NaN()
	if got := pathD([]Point{{X: nan, Y: 1}, {X: 2, Y: nan}, {X: 3, Y: 4}}); got != "" {
		t.Fatalf("a path of mostly NaN = %q, want empty", got)
	}
	got := pathD([]Point{{X: 1, Y: 2}, {X: nan, Y: 9}, {X: 3, Y: 4}})
	if strings.Contains(got, "NaN") {
		t.Fatalf("NaN survived into %q", got)
	}
	if got != "M1.0 2.0 L3.0 4.0" {
		t.Fatalf("path is %q", got)
	}
}

func TestDownsampleKeepsTheEnds(t *testing.T) {
	pts := make([]Point, 500)
	for i := range pts {
		pts[i] = Point{X: float64(i), Y: float64(i)}
	}
	got := downsample(pts, 120)
	if len(got) != 120 {
		t.Fatalf("downsampled to %d, want 120", len(got))
	}
	if got[0] != pts[0] {
		t.Fatal("downsampling moved the first point")
	}
	if got[len(got)-1] != pts[len(pts)-1] {
		t.Fatal("downsampling moved the last point")
	}
	// A short series is left exactly alone.
	short := pts[:10]
	if len(downsample(short, 120)) != 10 {
		t.Fatal("downsampling thinned a series shorter than the limit")
	}
}

// TestBarClassStaysInsideItsVocabulary — barClass and the .w0-.w20 block in
// app.css are two halves of one thing, and a .w21 would be silently unstyled.
func TestBarClassStaysInsideItsVocabulary(t *testing.T) {
	allowed := map[string]bool{}
	for i := 0; i <= 20; i++ {
		allowed["w"+itoa(i)] = true
	}
	for _, pct := range []float64{-50, -0.1, 0, 0.4, 2.5, 37, 50, 97.5, 100, 100.4, 1000, math.NaN(), math.Inf(1), math.Inf(-1)} {
		got := barClass(pct)
		if !allowed[got] {
			t.Fatalf("barClass(%v) = %q, which app.css does not define", pct, got)
		}
	}
	if got := barClass(0); got != "w0" {
		t.Fatalf("barClass(0) = %q", got)
	}
	if got := barClass(100); got != "w20" {
		t.Fatalf("barClass(100) = %q", got)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
