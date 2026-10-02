package main

import (
	"math"
	"math/rand"
	"sort"
)

// Ranking, and why it is stored rather than computed.
//
// The obvious design is to keep only the votes and fit an order to them — Elo,
// or Bradley-Terry. Both were rejected, and not on performance grounds. The
// problem is that they make the app feel arbitrary. A reader casts a handful of
// comparisons per book, which is nowhere near enough for a rating system to
// converge, so a book that has just beaten your favourite still sits in the
// middle of the table; and a duel cast deliberately to swap two books may move
// neither. The member is then arguing with a model instead of writing a list.
//
// Here the list IS the artifact. It is built by binary insertion — the same
// thing you would do with a pile of index cards — and edited afterwards by
// duels that move exactly what the member expected them to move. The votes
// table is the audit trail, plus the state of a half-finished insertion.

// pairKey identifies an unordered pair of books. Normalising on construction is
// what lets one map answer "have these two ever been compared?" regardless of
// which side each was shown on.
type pairKey struct{ lo, hi int64 }

func key(a, b int64) pairKey {
	if a > b {
		a, b = b, a
	}
	return pairKey{a, b}
}

// latestWinners collapses a vote history into a verdict per pair.
//
// Last vote wins, which is the mechanism by which a member changes their mind:
// re-run a duel, answer the other way, and the new answer simply overwrites.
// Votes must arrive oldest-first — Store.Votes guarantees that.
func latestWinners(votes []Vote) map[pairKey]int64 {
	out := make(map[pairKey]int64, len(votes))
	for _, v := range votes {
		out[key(v.WinnerID, v.LoserID)] = v.WinnerID
	}
	return out
}

// Insertion is the state of placing one book into a member's existing list.
//
// It is derived fresh from the votes on every request and never stored. That is
// what makes the duel loop survive a reload, a bail-out and a resume half an
// hour later: there is no session to lose, because the answers already given
// are the state.
type Insertion struct {
	Book     int64
	Opponent int64 // the next book to compare against; 0 when the place is settled
	Position int   // 1-based final position, valid only once Opponent is 0
	Asked    int   // comparisons already answered
	Total    int   // comparisons this insertion needs at most

	// AlreadyPlaced means the book is in the list, so there is nothing to
	// insert and Position is simply where it currently sits.
	//
	// This is a distinct state rather than just another Done, because the two
	// require opposite things of the caller: a settled insertion must be
	// written with InsertAt, and an already-placed one must NOT be — doing so
	// would put the book in the list twice.
	AlreadyPlaced bool

	lo, hi int
}

func (i Insertion) Done() bool { return i.Opponent == 0 }

// Remaining is for the progress indicator — "2 of 6".
func (i Insertion) Remaining() int {
	if n := i.Total - i.Asked; n > 0 {
		return n
	}
	return 0
}

// PlanInsertion replays the comparisons already cast for this book against the
// current list and returns either the next question or the settled position.
//
// Binary insertion costs ceil(log2(n+1)) comparisons, so placing the sixtieth
// book takes six taps rather than the sixty a linear scan would need, or the
// hundreds a rating system would want.
func PlanInsertion(order []int64, book int64, winners map[pairKey]int64) Insertion {
	// A book that is already ranked has nothing to insert. Without this the
	// binary search eventually reaches the book itself, finds no vote for the
	// pair (nothing ever beats itself), and asks the reader to choose between a
	// book and that same book.
	if at := indexOf(order, book); at >= 0 {
		return Insertion{Book: book, AlreadyPlaced: true, Position: at + 1}
	}

	ins := Insertion{Book: book, lo: 0, hi: len(order), Total: comparisonsFor(len(order))}

	for ins.lo < ins.hi {
		mid := int(uint(ins.lo+ins.hi) >> 1)
		opponent := order[mid]

		winner, voted := winners[key(book, opponent)]
		if !voted {
			// This is the question we still need answered. Everything before
			// it has been replayed, so lo/hi describe exactly what is known.
			ins.Opponent = opponent
			return ins
		}
		ins.Asked++
		if winner == book {
			ins.hi = mid // the new book is better than the midpoint
		} else {
			ins.lo = mid + 1
		}
	}

	ins.Position = ins.lo + 1
	return ins
}

// comparisonsFor is ceil(log2(n+1)) — the worst case for binary insertion into
// n items, and an upper bound rather than an exact count: when the bracket
// splits unevenly a lucky path settles a place in one comparison fewer.
//
// Computed by halving rather than with math.Log2, so there is no float rounding
// to reason about at the powers of two.
func comparisonsFor(n int) int {
	c := 0
	for span := n + 1; span > 1; span = (span + 1) / 2 {
		c++
	}
	return c
}

// nextOpponents names the books the following comparison could involve — one
// for each way this one is answered.
//
// It exists so the page can preload those covers while the reader is looking at
// the current pair. Two images either way, and a cover is the only heavy thing
// on the screen, so prefetching them is what makes a run of six taps feel
// instant without any client-side navigation.
func (i Insertion) nextOpponents(order []int64) []int64 {
	if i.Done() {
		return nil
	}
	mid := int(uint(i.lo+i.hi) >> 1)

	var out []int64
	// If the new book wins, the bracket becomes [lo, mid).
	if lo, hi := i.lo, mid; lo < hi {
		out = append(out, order[int(uint(lo+hi)>>1)])
	}
	// If it loses, [mid+1, hi).
	if lo, hi := mid+1, i.hi; lo < hi {
		out = append(out, order[int(uint(lo+hi)>>1)])
	}
	return out
}

// PickRefinement chooses two ranked books to argue about.
//
// It prefers near neighbours that have never been compared, because that is
// where a list is genuinely uncertain: binary insertion pins a book's
// approximate region in six taps but never compares it with most of its
// immediate neighbours, so the local order within a few places is the part
// built on the least evidence.
//
// The pair is returned in random order. Always showing the currently
// higher-ranked book first would both leak the existing ranking and bias the
// answer towards it, quietly making the list unfalsifiable.
func PickRefinement(order []int64, winners map[pairKey]int64, rnd *rand.Rand) (int64, int64, bool) {
	n := len(order)
	if n < 2 {
		return 0, 0, false
	}

	pick := func(i, j int) (int64, int64) {
		if rnd.Intn(2) == 0 {
			return order[i], order[j]
		}
		return order[j], order[i]
	}

	const maxGap = 3
	for attempt := 0; attempt < 200; attempt++ {
		i := rnd.Intn(n - 1)
		j := i + 1 + rnd.Intn(maxGap)
		if j >= n {
			continue
		}
		if _, voted := winners[key(order[i], order[j])]; !voted {
			a, b := pick(i, j)
			return a, b, true
		}
	}

	// Every nearby pair has already been settled. Offer a neighbouring pair
	// anyway: re-answering is how somebody changes their mind, and a page that
	// says "nothing left to compare" when there obviously is reads as broken.
	i := rnd.Intn(n - 1)
	a, b := pick(i, i+1)
	return a, b, true
}

// InsertAt places book at a 1-based position, returning a new slice.
//
// A position past the end appends and a position below 1 prepends, so a
// bail-out mid-insertion cannot produce an invalid list.
func InsertAt(order []int64, book int64, position int) []int64 {
	idx := position - 1
	if idx < 0 {
		idx = 0
	}
	if idx > len(order) {
		idx = len(order)
	}
	out := make([]int64, 0, len(order)+1)
	out = append(out, order[:idx]...)
	out = append(out, book)
	out = append(out, order[idx:]...)
	return out
}

// Lift applies a refinement duel: the winner moves to immediately above the
// loser, and nothing else moves.
//
// This is the minimal change that makes the list agree with the vote. Every
// pair not involving the winner keeps its relative order; the winner's own
// relations to the books it jumped necessarily change, which is unavoidable —
// a list is a total order, so promoting a book past one rival promotes it past
// everything between them too.
//
// Returns moved=false when the list already agreed, so the caller can say "you
// already had it that way" rather than claiming a change.
func Lift(order []int64, winner, loser int64) (out []int64, moved bool) {
	wi, li := indexOf(order, winner), indexOf(order, loser)
	if wi < 0 || li < 0 || wi < li {
		return order, false
	}

	out = make([]int64, 0, len(order))
	for i, id := range order {
		if i == li {
			out = append(out, winner)
		}
		if i != wi {
			out = append(out, id)
		}
	}
	return out, true
}

func indexOf(order []int64, id int64) int {
	for i, x := range order {
		if x == id {
			return i
		}
	}
	return -1
}

// Unplaced lists books a member has finished but not yet ranked, oldest finish
// first so the backlog is cleared in the order they were read.
//
// Abandoned books are deliberately absent. You cannot rank what you did not
// finish, and an abandonment is already expressed — loudly — by being an
// abandonment.
func Unplaced(shelf map[int64]ShelfEntry, order []int64) []int64 {
	ranked := make(map[int64]bool, len(order))
	for _, id := range order {
		ranked[id] = true
	}
	var out []ShelfEntry
	for _, e := range shelf {
		if e.State == StateFinished && !ranked[e.BookID] {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].FinishedAt.Equal(out[j].FinishedAt) {
			return out[i].FinishedAt.Before(out[j].FinishedAt)
		}
		return out[i].BookID < out[j].BookID
	})
	ids := make([]int64, len(out))
	for i, e := range out {
		ids[i] = e.BookID
	}
	return ids
}

// normalized maps a 1-based position in a list of n into (0,1), best nearest 0.
//
// It is the midpoint of the band the book occupies rather than (pos-1)/(n-1),
// which matters at the edges: a one-book list would otherwise claim its single
// entry is the best book in the world with perfect confidence. Here it scores
// 0.5 — exactly as uninformative as it should be.
func normalized(position, n int) float64 {
	if n <= 0 {
		return 0.5
	}
	return (float64(position) - 0.5) / float64(n)
}

// Placement is one member's opinion of one book, as a comparable number.
type Placement struct {
	MemberID int64
	Position int     // their 1-based position
	Of       int     // out of how many books they have ranked
	Norm     float64 // position normalized into (0,1)
}

// ClubEntry is one row of the club's canon.
type ClubEntry struct {
	Book     Book
	Position int // 1-based within the club list
	Score    float64
	Readers  int

	// Projected is this book's position scaled to a hundred, which is what
	// makes it comparable to Penguin's rank while the club has read far fewer
	// than a hundred books. Being third of twelve is not being third of a
	// hundred, and comparing the raw numbers would make every early finisher
	// look wildly over-rated.
	Projected int
	Delta     int // Penguin's rank minus Projected; positive means we rate it higher

	Spread    float64 // widest disagreement, 0..1
	Best      Placement
	Worst     Placement
	byMembers []Placement
}

func (c ClubEntry) Placements() []Placement { return c.byMembers }

// BuildClub aggregates every member's list into one.
//
// The club's score for a book is the mean of each reader's normalized position
// for it. Normalizing first is what keeps a member who has read ninety books
// from outweighing one who has read nine — each contributes an opinion, not a
// row count.
//
// Books with a single reader are returned separately rather than mixed in: one
// person's placement is not a club verdict, and letting it sort against
// genuinely agreed books is how a list stops being trustworthy.
func BuildClub(books []Book, rankings map[int64][]int64) (agreed, single []ClubEntry) {
	byID := make(map[int64]Book, len(books))
	for _, b := range books {
		byID[b.ID] = b
	}

	places := map[int64][]Placement{}
	for memberID, order := range rankings {
		for i, bookID := range order {
			places[bookID] = append(places[bookID], Placement{
				MemberID: memberID,
				Position: i + 1,
				Of:       len(order),
				Norm:     normalized(i+1, len(order)),
			})
		}
	}

	for bookID, ps := range places {
		book, ok := byID[bookID]
		if !ok {
			continue // a ranking row for a book no longer in the catalogue
		}
		sort.Slice(ps, func(i, j int) bool { return ps[i].Norm < ps[j].Norm })

		sum := 0.0
		for _, p := range ps {
			sum += p.Norm
		}
		entry := ClubEntry{
			Book:      book,
			Score:     sum / float64(len(ps)),
			Readers:   len(ps),
			Best:      ps[0],
			Worst:     ps[len(ps)-1],
			Spread:    ps[len(ps)-1].Norm - ps[0].Norm,
			byMembers: ps,
		}
		if len(ps) == 1 {
			single = append(single, entry)
		} else {
			agreed = append(agreed, entry)
		}
	}

	sortClub(agreed)
	sortClub(single)

	// Projected and Delta are only meaningful against the agreed list's own
	// length, so they are filled after sorting.
	for i := range agreed {
		agreed[i].Position = i + 1
		agreed[i].Projected = projectTo100(i+1, len(agreed))
		agreed[i].Delta = agreed[i].Book.Rank - agreed[i].Projected
	}
	for i := range single {
		single[i].Position = i + 1
	}
	return agreed, single
}

// sortClub orders by score, then by how many people have read it (a verdict
// four people agree on outranks a coin-flip between two), then by Penguin's
// rank so the order is total and stable.
func sortClub(entries []ClubEntry) {
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		switch {
		case a.Score != b.Score:
			return a.Score < b.Score
		case a.Readers != b.Readers:
			return a.Readers > b.Readers
		default:
			return a.Book.Rank < b.Book.Rank
		}
	})
}

// projectTo100 scales a position in a list of n onto a hundred places, so a
// club twelve books in can still be compared with a hundred-book list.
func projectTo100(position, n int) int {
	if n <= 0 {
		return 0
	}
	p := int(math.Round(normalized(position, n) * 100))
	if p < 1 {
		p = 1
	}
	if p > 100 {
		p = 100
	}
	return p
}
