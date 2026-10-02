package main

import "sort"

// Whose taste matches whose, which books the club cannot agree on, and where
// the club's canon departs from Penguin's. All of it is computed from the
// rankings on every request — there is nothing here to keep up to date.

// minCommon is how many books two members must both have ranked before their
// agreement score is shown at all.
//
// Below this the number is noise that reads as fact: agree about four books and
// a correlation of 1.0 appears, which would have the pair believing they are
// literary soulmates on the evidence of having both liked Gatsby.
const minCommon = 5

type Agreement struct {
	A, B     *Member
	Common   int
	Rho      float64 // -1 to 1
	Shown    bool    // false when Common < minCommon
	Together int     // percent form of Rho, for the UI
}

// Label turns the coefficient into the sentence people actually want.
func (a Agreement) Label() string {
	switch {
	case !a.Shown:
		return "not enough overlap yet"
	case a.Rho >= 0.8:
		return "the same person"
	case a.Rho >= 0.5:
		return "broadly agree"
	case a.Rho >= 0.2:
		return "loosely agree"
	case a.Rho > -0.2:
		return "unrelated taste"
	case a.Rho > -0.5:
		return "often disagree"
	default:
		return "opposites"
	}
}

// Spearman measures how similarly two members ordered the books they have both
// ranked.
//
// Only the shared books count, and they are re-ranked within that shared set
// before comparing: if you have read ninety books and I have read nine, what
// our agreement is about is those nine. Comparing raw positions instead would
// score every pair as disagreeing simply for having read different amounts.
//
// Positions are unique within a member's list, so there are never ties and the
// short form of the coefficient is exact.
func Spearman(orderA, orderB []int64) (rho float64, common int, ok bool) {
	posB := make(map[int64]int, len(orderB))
	for i, id := range orderB {
		posB[id] = i
	}

	// Walking orderA keeps the result deterministic and already sorted by A's
	// opinion, so A's rank is just the loop index.
	type pair struct{ inA, inB int }
	var shared []pair
	for i, id := range orderA {
		if j, found := posB[id]; found {
			shared = append(shared, pair{inA: i, inB: j})
		}
	}
	common = len(shared)
	if common < 2 {
		// n(n^2-1) is zero for n<2; there is also simply nothing to correlate.
		return 0, common, false
	}

	// Re-rank within the shared set: order by B's opinion and the index becomes
	// B's rank among the shared books.
	byB := make([]int, common)
	for i := range shared {
		byB[i] = i
	}
	sort.Slice(byB, func(i, j int) bool { return shared[byB[i]].inB < shared[byB[j]].inB })
	rankInB := make([]int, common)
	for rank, idx := range byB {
		rankInB[idx] = rank
	}

	var sumD2 float64
	for rankInA := range shared {
		d := float64(rankInA - rankInB[rankInA])
		sumD2 += d * d
	}

	n := float64(common)
	rho = 1 - (6*sumD2)/(n*(n*n-1))
	return rho, common, common >= minCommon
}

// Agreements is every pair of members, most alike first. Fifteen rows for a
// club of six, so there is no reason to be clever about it.
//
// Pairs below the overlap threshold are kept rather than dropped — "you and Mia
// have only three books in common" is useful information, and silently omitting
// the pair looks like a bug.
func Agreements(members []Member, rankings map[int64][]int64) []Agreement {
	byID := make(map[int64]*Member, len(members))
	for i := range members {
		byID[members[i].ID] = &members[i]
	}

	var out []Agreement
	for i := 0; i < len(members); i++ {
		for j := i + 1; j < len(members); j++ {
			a, b := members[i], members[j]
			rho, common, shown := Spearman(rankings[a.ID], rankings[b.ID])
			out = append(out, Agreement{
				A:        byID[a.ID],
				B:        byID[b.ID],
				Common:   common,
				Rho:      rho,
				Shown:    shown,
				Together: int(rho * 100),
			})
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		// Unshown pairs sort to the bottom regardless of the noise in their
		// coefficient, then by agreement, then by overlap so the better-
		// evidenced of two equal scores comes first.
		if out[i].Shown != out[j].Shown {
			return out[i].Shown
		}
		if out[i].Rho != out[j].Rho {
			return out[i].Rho > out[j].Rho
		}
		return out[i].Common > out[j].Common
	})
	return out
}

// Involving filters the pair list down to one member's own rows, for the
// "closest to you" strip at the top of the taste page.
func Involving(all []Agreement, memberID int64) []Agreement {
	var out []Agreement
	for _, a := range all {
		if (a.A != nil && a.A.ID == memberID) || (a.B != nil && a.B.ID == memberID) {
			out = append(out, a)
		}
	}
	return out
}

// Other names whichever side of the pair is not the given member, so a row can
// be rendered as "you and X" without the template doing the comparison.
func (a Agreement) Other(memberID int64) *Member {
	if a.A != nil && a.A.ID == memberID {
		return a.B
	}
	return a.A
}

// Divisive returns the books the club disagrees about most, widest first, and
// Unanimous returns the ones it agrees about most.
//
// Both read Spread off the club entries, which is the gap between the member
// who placed a book highest and the one who placed it lowest. Standard
// deviation would be the more conventional choice and is the wrong one here:
// the interesting fact about a divisive book is the extremes themselves — one
// person's third-favourite is another's worst — and that is exactly what a
// deviation smooths away.
func Divisive(entries []ClubEntry, n int) []ClubEntry {
	return topBySpread(entries, n, true)
}

func Unanimous(entries []ClubEntry, n int) []ClubEntry {
	return topBySpread(entries, n, false)
}

func topBySpread(entries []ClubEntry, n int, widest bool) []ClubEntry {
	out := make([]ClubEntry, 0, len(entries))
	for _, e := range entries {
		// Only books more than one person has ranked can be disagreed about.
		if e.Readers >= 2 {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Spread != out[j].Spread {
			if widest {
				return out[i].Spread > out[j].Spread
			}
			return out[i].Spread < out[j].Spread
		}
		// More readers is stronger evidence either way.
		return out[i].Readers > out[j].Readers
	})
	return clamp(out, n)
}

// Risers are the books the club rates far above Penguin's readers; Fallers are
// the ones it rates far below.
//
// Delta is Penguin's rank minus the club's position scaled to a hundred, so a
// positive number means the club thinks more of a book than Penguin's readers
// did. Scaling first is what makes the comparison honest while the club is
// still twelve books in — see ClubEntry.Projected.
func Risers(entries []ClubEntry, n int) []ClubEntry {
	return topByDelta(entries, n, true)
}

func Fallers(entries []ClubEntry, n int) []ClubEntry {
	return topByDelta(entries, n, false)
}

func topByDelta(entries []ClubEntry, n int, rising bool) []ClubEntry {
	out := make([]ClubEntry, len(entries))
	copy(out, entries)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Delta != out[j].Delta {
			if rising {
				return out[i].Delta > out[j].Delta
			}
			return out[i].Delta < out[j].Delta
		}
		return out[i].Readers > out[j].Readers
	})
	// A book the club happens to agree with Penguin about is not a story, so
	// rows with no movement are dropped from both ends.
	kept := out[:0]
	for _, e := range out {
		if (rising && e.Delta > 0) || (!rising && e.Delta < 0) {
			kept = append(kept, e)
		}
	}
	return clamp(kept, n)
}

func clamp[T any](s []T, n int) []T {
	if n > 0 && len(s) > n {
		return s[:n]
	}
	return s
}
