// Command fetchmeta downloads a cover image for each book in the catalogue.
//
//	go run ./tools/fetchmeta              # fetch what is missing
//	go run ./tools/fetchmeta -force       # re-fetch everything
//	go run ./tools/fetchmeta -only 57     # just one BOOK ID, after fixing it by hand
//
// It is a one-off development tool and is never run in production — the covers
// it writes are committed to the repository and embedded in the binary, so the
// deployed app makes no outbound requests at all.
//
// WHAT IT DELIBERATELY DOES NOT DO: write to books.json. The titles, authors and
// first-publication years there are curated by hand, and a search API is simply
// worse at that job — ask it for Dracula and it will happily hand back a 2003
// Penguin Classics reprint, whose "first publish year" is 2003. So this tool
// only fetches images, and REPORTS year disagreements for a human to judge
// rather than acting on them.
//
// Expect roughly one in six covers to be wrong or missing. Search matches on
// title and author, and for a book with forty editions it picks one more or less
// arbitrarily; for Homer it may pick a study guide. Check the shelf page
// afterwards, delete the bad ones, and either re-run with -only or drop a file
// in by hand. A missing cover is not an error: the app falls back to a
// typographic tile.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// Open Library asks that tools identify themselves, and a request without a
// descriptive User-Agent may be refused.
const userAgent = "classics-bookclub/1.0 (private book club tool; github.com/LeonardZimdars/classics)"

// One request a second. Nothing here is urgent, the whole run is a hundred
// books, and being a good citizen of a free service costs two minutes.
const politeDelay = time.Second

type book struct {
	ID     int    `json:"id"`
	Rank   int    `json:"rank"`
	Title  string `json:"title"`
	Author string `json:"author"`
	Year   int    `json:"year"`
	Pages  int    `json:"pages"`
}

type searchResult struct {
	Docs []struct {
		Title            string   `json:"title"`
		AuthorName       []string `json:"author_name"`
		FirstPublishYear int      `json:"first_publish_year"`
		CoverID          int      `json:"cover_i"`
	} `json:"docs"`
}

func main() {
	var (
		catalogue = flag.String("books", "books.json", "path to the catalogue")
		outDir    = flag.String("out", filepath.Join("static", "covers"), "where to write covers")
		force     = flag.Bool("force", false, "re-fetch covers that already exist")
		only      = flag.Int("only", 0, "fetch just this one book id")
	)
	flag.Parse()

	if err := run(*catalogue, *outDir, *force, *only); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(cataloguePath, outDir string, force bool, only int) error {
	raw, err := os.ReadFile(cataloguePath)
	if err != nil {
		return err
	}
	var books []book
	if err := json.Unmarshal(raw, &books); err != nil {
		return fmt.Errorf("%s: %w", cataloguePath, err)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	client := &http.Client{Timeout: 30 * time.Second}
	var (
		fetched, skipped int
		missing          []book
		yearDisagrees    []string
	)

	for _, b := range books {
		if only != 0 && b.ID != only {
			continue
		}
		// Named by id, never by rank. They were the same number until the
		// catalogue was corrected against Penguin's list; a cover named by rank
		// would now be attached to whichever book moved into that position.
		dest := filepath.Join(outDir, fmt.Sprintf("%03d.jpg", b.ID))
		if !force {
			if _, err := os.Stat(dest); err == nil {
				skipped++
				continue
			}
		}

		doc, err := search(client, b)
		if err != nil {
			fmt.Printf("%3d  %-44s SEARCH FAILED: %v\n", b.ID, trim(b.Title, 44), err)
			missing = append(missing, b)
			time.Sleep(politeDelay)
			continue
		}
		if doc == nil || doc.CoverID == 0 {
			fmt.Printf("%3d  %-44s no cover found\n", b.ID, trim(b.Title, 44))
			missing = append(missing, b)
			time.Sleep(politeDelay)
			continue
		}

		// Reported for a human to look at, never acted on. A disagreement
		// usually means the search matched a reprint, which also makes its
		// cover suspect — so these are the ones to eyeball first.
		if doc.FirstPublishYear != 0 && b.Year > 0 && doc.FirstPublishYear != b.Year {
			yearDisagrees = append(yearDisagrees, fmt.Sprintf(
				"%3d  %-40s catalogue says %d, Open Library says %d  (matched %q by %s)",
				b.ID, trim(b.Title, 40), b.Year, doc.FirstPublishYear,
				trim(doc.Title, 30), firstOf(doc.AuthorName)))
		}

		n, err := download(client, fmt.Sprintf("https://covers.openlibrary.org/b/id/%d-L.jpg", doc.CoverID), dest)
		if err != nil {
			fmt.Printf("%3d  %-44s DOWNLOAD FAILED: %v\n", b.ID, trim(b.Title, 44), err)
			missing = append(missing, b)
		} else {
			fmt.Printf("%3d  %-44s %6d bytes\n", b.ID, trim(b.Title, 44), n)
			fetched++
		}
		time.Sleep(politeDelay)
	}

	fmt.Printf("\n%d fetched, %d already present, %d without a cover\n", fetched, skipped, len(missing))
	if len(missing) > 0 {
		fmt.Println("\nNo cover (the app will draw a typographic tile instead):")
		for _, b := range missing {
			fmt.Printf("  %3d  %s — %s\n", b.ID, b.Title, b.Author)
		}
	}
	if len(yearDisagrees) > 0 {
		fmt.Println("\nYear disagreements — check these covers first, the match may be a reprint:")
		for _, line := range yearDisagrees {
			fmt.Println("  " + line)
		}
	}
	fmt.Println("\nNow open the shelf and look at it. Delete anything wrong and re-run with -only <id>.")
	return nil
}

func search(client *http.Client, b book) (*struct {
	Title            string   `json:"title"`
	AuthorName       []string `json:"author_name"`
	FirstPublishYear int      `json:"first_publish_year"`
	CoverID          int      `json:"cover_i"`
}, error) {
	q := url.Values{
		"title":  {b.Title},
		"author": {b.Author},
		"limit":  {"1"},
		"fields": {"title,author_name,first_publish_year,cover_i"},
	}
	req, err := http.NewRequest(http.MethodGet, "https://openlibrary.org/search.json?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("search returned %s", resp.Status)
	}

	var result searchResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	if len(result.Docs) == 0 {
		return nil, nil
	}
	return &result.Docs[0], nil
}

// download writes to a temporary file and renames on success, so an interrupted
// run never leaves a truncated JPEG that the next run would skip as "present".
func download(client *http.Client, src, dest string) (int64, error) {
	req, err := http.NewRequest(http.MethodGet, src, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("cover returned %s", resp.Status)
	}

	tmp, err := os.CreateTemp(filepath.Dir(dest), ".cover-*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())

	n, err := io.Copy(tmp, resp.Body)
	if err != nil {
		tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	// Open Library answers a missing cover with a tiny placeholder rather than a
	// 404, so anything this small is not a real cover.
	if n < 1000 {
		return 0, fmt.Errorf("only %d bytes, probably a placeholder", n)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return 0, err
	}
	return n, os.Rename(tmp.Name(), dest)
}

func trim(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func firstOf(s []string) string {
	if len(s) == 0 {
		return "unknown"
	}
	return s[0]
}
