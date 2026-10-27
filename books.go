package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// The catalogue is a hand-curated JSON file embedded in the binary, not
// something fetched at runtime.
//
// It was curated by hand rather than pulled from a book API on purpose. The
// field that matters most for the ours-versus-theirs comparison is `rank`,
// Penguin's reader-voted position, which no API knows at all; and the field
// after that is `year`, the year of FIRST publication, which search APIs
// confidently get wrong by returning whichever reprint they happen to index. A
// 2003 Penguin Classics edition of Dracula is not a 2003 book.
//
// `pages` is one representative edition's length and is only ever used for the
// club-wide projection. Nobody's personal progress is measured against it —
// that uses shelf.edition_pages, because editions disagree by hundreds of
// pages and a page number means nothing without one.

// `id` is the book's stable identity and is deliberately NOT its rank.
//
// They were the same number until the catalogue was corrected against
// Penguin's published list, which moved 57 of the hundred. Everything the club
// writes — a shelf row, a reading, a note, a placement — references a book by
// id, and the cover files are named by it, so id has to stay put while rank is
// free to be whatever Penguin's readers actually voted. Renumbering ids to
// match rank again would silently repoint every one of those rows at a
// different book.
type seedBook struct {
	ID     int    `json:"id"`
	Rank   int    `json:"rank"`
	Title  string `json:"title"`
	Author string `json:"author"`
	Year   int    `json:"year"`
	Pages  int    `json:"pages"`
}

// parseBooks validates as it decodes. A malformed catalogue must fail at boot,
// loudly, rather than seed a database that is missing book 57 forever — the
// seed only runs against an empty table, so a bad first boot is sticky.
func parseBooks(raw []byte) ([]seedBook, error) {
	var books []seedBook
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&books); err != nil {
		return nil, fmt.Errorf("books.json: %w", err)
	}
	if len(books) == 0 {
		return nil, fmt.Errorf("books.json: empty catalogue")
	}

	seenID := map[int]bool{}
	seenRank := map[int]bool{}
	seenTitle := map[string]bool{}
	for i, b := range books {
		switch {
		case b.ID <= 0:
			return nil, fmt.Errorf("books.json entry %d: id %d is not positive", i, b.ID)
		case seenID[b.ID]:
			return nil, fmt.Errorf("books.json: id %d appears twice", b.ID)
		case b.Rank <= 0:
			return nil, fmt.Errorf("books.json entry %d: rank %d is not positive", i, b.Rank)
		case seenRank[b.Rank]:
			return nil, fmt.Errorf("books.json: rank %d appears twice", b.Rank)
		case strings.TrimSpace(b.Title) == "":
			return nil, fmt.Errorf("books.json rank %d: empty title", b.Rank)
		case seenTitle[b.Title]:
			return nil, fmt.Errorf("books.json: %q appears twice", b.Title)
		case strings.TrimSpace(b.Author) == "":
			return nil, fmt.Errorf("books.json %q: empty author", b.Title)
		case b.Pages <= 0:
			return nil, fmt.Errorf("books.json %q: pages must be positive, got %d", b.Title, b.Pages)
		case b.Year == 0:
			// Year 0 does not exist, and it is also what an absent field
			// decodes to — so it is always a mistake rather than a date.
			return nil, fmt.Errorf("books.json %q: missing year", b.Title)
		}
		seenID[b.ID] = true
		seenRank[b.Rank] = true
		seenTitle[b.Title] = true
	}
	return books, nil
}
