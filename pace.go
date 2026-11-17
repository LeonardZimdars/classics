package main

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// Where everybody is in the current book, and when at this rate the club
// finishes all hundred.

// PacePoint is one reading, as a fraction of the way through.
type PacePoint struct {
	At  time.Time
	Pct float64
}

// PaceSeries is one member's journey through one book.
type PaceSeries struct {
	Member  *Member
	Points  []PacePoint
	Current float64 // the latest reading, or 100 once finished
	Pages   int     // this member's edition length
	Unit    string
	State   string
	Done    bool
}

// TracksPercent reports that this member has no page numbers to show — the
// chart is in percent for everybody regardless, so this only changes a caption.
func (p PaceSeries) TracksPercent() bool { return p.Unit == UnitPercent }

// TracksChapters reports the same thing for somebody listening to an audiobook,
// and changes the same single caption.
func (p PaceSeries) TracksChapters() bool { return p.Unit == UnitChapters }

func (p PaceSeries) ColourClass() string {
	if p.Member == nil {
		return "c0"
	}
	return p.Member.ColourClass()
}

// BuildPace turns shelf rows and page readings into one comparable line per
// member.
//
// Everything is in percent rather than pages, because the six members are
// reading six editions with six different page counts and a chart of raw page
// numbers would make whoever owns the large-print copy look like a prodigy.
func BuildPace(members []Member, book Book, shelf []ShelfEntry, readings []Reading, now time.Time) []PaceSeries {
	byID := make(map[int64]*Member, len(members))
	for i := range members {
		byID[members[i].ID] = &members[i]
	}
	entries := make(map[int64]ShelfEntry, len(shelf))
	for _, e := range shelf {
		if e.BookID == book.ID {
			entries[e.MemberID] = e
		}
	}
	grouped := map[int64][]Reading{}
	for _, r := range readings {
		if r.BookID == book.ID {
			grouped[r.MemberID] = append(grouped[r.MemberID], r)
		}
	}

	var out []PaceSeries
	for i := range members {
		m := &members[i]
		entry, reading := entries[m.ID]
		if !reading {
			continue // has not opened it; an absent line is the honest display
		}
		pages := entry.Pages(book.Pages)

		series := PaceSeries{
			Member: byID[m.ID],
			Pages:  pages,
			Unit:   entry.Unit,
			State:  entry.State,
			Done:   entry.Done(),
			// Everybody starts at nothing. Without this anchor a member with a
			// single reading has one point and therefore no line at all.
			Points: []PacePoint{{At: entry.StartedAt, Pct: 0}},
		}

		rs := grouped[m.ID]
		sort.Slice(rs, func(i, j int) bool { return rs[i].At.Before(rs[j].At) })
		for _, r := range rs {
			series.Points = append(series.Points, PacePoint{
				At:  r.At,
				Pct: pctOf(r.Page, pages),
			})
		}

		switch entry.State {
		case StateFinished:
			// Finishing is the hundred percent mark whatever the last logged
			// page said — people stop logging near the end.
			series.Points = append(series.Points, PacePoint{At: entry.FinishedAt, Pct: 100})
			series.Current = 100
		case StateAbandoned:
			series.Current = series.Points[len(series.Points)-1].Pct
		default:
			series.Current = series.Points[len(series.Points)-1].Pct
		}
		out = append(out, series)
	}
	return out
}

func pctOf(page, pages int) float64 {
	if pages <= 0 {
		return 0
	}
	pct := float64(page) / float64(pages) * 100
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

// Projection is the long joke: at the observed rate, when is the club done with
// all hundred?
type Projection struct {
	Valid  bool
	Reason string // why there is no number yet, in words for the page

	BooksDone int
	BooksLeft int
	PagesDone int
	PagesLeft int

	Elapsed     time.Duration
	PagesPerDay float64
	ETA         time.Time
}

// Confidence hedges honestly. One finished book is not a trend, and the page
// should not pretend otherwise.
func (p Projection) Confidence() string {
	switch {
	case !p.Valid:
		return ""
	case p.BooksDone < 2:
		return "on the evidence of a single book, so: a guess"
	case p.BooksDone < 5:
		return fmt.Sprintf("on the evidence of %d books, so treat it loosely", p.BooksDone)
	default:
		return fmt.Sprintf("based on %d books finished together", p.BooksDone)
	}
}

// YearsLeft is the headline number when the answer is absurd, which it will be.
func (p Projection) YearsLeft() float64 {
	if !p.Valid {
		return 0
	}
	return p.ETA.Sub(time.Now()).Hours() / 24 / 365.25
}

// Project estimates when the club finishes the hundred.
//
// The rate is total pages the club has finished together divided by the
// calendar time since it started reading — deliberately wall-clock, not time
// spent reading. The gaps between books are part of how fast a book club
// actually moves, and a rate that excluded them would promise a date the club
// has never once hit.
//
// A book counts as done when every member has finished or abandoned it — or
// when it was latched open earlier, which is the same gate that opens the
// vault. One person racing ahead does not move the club.
func Project(books []Book, shelf []ShelfEntry, latched map[int64]bool, memberCount int, now time.Time) Projection {
	if memberCount <= 0 {
		return Projection{Reason: "no members yet"}
	}

	doneCount := map[int64]int{}
	var earliest time.Time
	for _, e := range shelf {
		if e.Done() {
			doneCount[e.BookID]++
		}
		if !e.StartedAt.IsZero() && (earliest.IsZero() || e.StartedAt.Before(earliest)) {
			earliest = e.StartedAt
		}
	}

	var p Projection
	for _, b := range books {
		// A book the club finished stays finished. Without the latch here, two
		// friends joining would push the denominator up and un-finish books the
		// club had already read together — the projection would lurch backwards
		// every time the club grew.
		if latched[b.ID] || doneCount[b.ID] >= memberCount {
			p.BooksDone++
			p.PagesDone += b.Pages
		} else {
			p.BooksLeft++
			p.PagesLeft += b.Pages
		}
	}

	switch {
	case p.BooksDone == 0:
		p.Reason = "finish one together and this starts working"
		return p
	case p.BooksLeft == 0:
		p.Reason = "you have read all of them. Go outside"
		return p
	case earliest.IsZero():
		p.Reason = "no start dates recorded"
		return p
	}

	p.Elapsed = now.Sub(earliest)
	days := p.Elapsed.Hours() / 24
	if days < 1 {
		// Finishing a book on the first day would otherwise project the whole
		// hundred inside a fortnight.
		p.Reason = "too early to tell — give it a week"
		return p
	}

	p.PagesPerDay = float64(p.PagesDone) / days
	if p.PagesPerDay <= 0 || math.IsInf(p.PagesPerDay, 0) {
		p.Reason = "no measurable pace yet"
		return p
	}

	daysLeft := float64(p.PagesLeft) / p.PagesPerDay
	// A rate slow enough to overflow a date is funnier as a sentence than as
	// the year 847,000.
	if daysLeft > 365.25*500 {
		p.Reason = "at this rate, not within anybody's lifetime"
		return p
	}

	p.ETA = now.Add(time.Duration(daysLeft * 24 * float64(time.Hour)))
	p.Valid = true
	return p
}

// RoundStatus is the current book's state across the club.
type RoundStatus struct {
	Round     Round
	Book      Book
	Target    time.Time
	Series    []PaceSeries
	DoneCount int
	Total     int
}

// DaysLate is positive when the club is past its soft target, negative while
// there is still time. Nothing acts on it; the round page just says it out
// loud, which is the entire mechanism.
func (r RoundStatus) DaysLate(now time.Time) int {
	return int(math.Floor(now.Sub(r.Target).Hours() / 24))
}

func (r RoundStatus) Everybody() bool { return r.Total > 0 && r.DoneCount >= r.Total }
