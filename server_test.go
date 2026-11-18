package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

const testInvite = "open-sesame"

func newTestServer(t *testing.T) (*Server, *Store, []Member, []Book) {
	t.Helper()
	store, members, books := newTestStore(t)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// sendCSP is on in tests for the same reason it is on in development: the
	// header is the thing being asserted.
	srv, err := NewServer(store, NewAuth("test-secret", testInvite, false), log, time.UTC, true)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return srv, store, members, books
}

// authed builds a request carrying a session cookie signed by the real Auth, so
// every test goes through the actual middleware rather than a bare handler.
func authed(t *testing.T, srv *Server, method, target string, form url.Values, memberID int64) *http.Request {
	t.Helper()
	var r *http.Request
	if form != nil {
		r = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	r.AddCookie(&http.Cookie{
		Name:  sessionCookie,
		Value: srv.auth.sign(memberID, time.Now().Add(time.Hour)),
	})
	return r
}

func get(t *testing.T, srv *Server, target string, memberID int64) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, authed(t, srv, http.MethodGet, target, nil, memberID))
	return w
}

func post(t *testing.T, srv *Server, target string, form url.Values, memberID int64) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, authed(t, srv, http.MethodPost, target, form, memberID))
	return w
}

// follow chases redirects the way a browser would, so a test can exercise a
// whole post-redirect-get flow.
func follow(t *testing.T, srv *Server, w *httptest.ResponseRecorder, memberID int64) (string, *httptest.ResponseRecorder) {
	t.Helper()
	target := ""
	for hops := 0; hops < 12; hops++ {
		if w.Code < 300 || w.Code >= 400 {
			return target, w
		}
		target = w.Header().Get("Location")
		if target == "" {
			t.Fatalf("a %d with no Location header", w.Code)
		}
		w = get(t, srv, target, memberID)
	}
	t.Fatal("redirect loop")
	return "", nil
}

// everyGET is every page a member can reach. A new route belongs here.
var everyGET = []string{"/", "/books/1", "/me", "/ours", "/taste", "/round", "/duel", "/place/1", "/account"}

// TestEveryPageRendersOnAFreshDatabase. A crash on first run is the worst
// possible time for one: nobody has done anything yet, so every list is empty
// and every pointer is the one a handler forgot to check.
func TestEveryPageRendersOnAFreshDatabase(t *testing.T) {
	srv, _, members, _ := newTestServer(t)
	me := members[0].ID

	for _, path := range everyGET {
		_, w := follow(t, srv, get(t, srv, path, me), me)
		if w.Code != http.StatusOK {
			t.Errorf("GET %s on an empty database: %d\n%s", path, w.Code, truncate(w.Body.String()))
		}
	}
	// And the pages with no session.
	for _, path := range []string{"/login", "/signup"} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("GET %s: %d", path, w.Code)
		}
	}
}

// TestNoPageCarriesAnInlineStyle guards the constraint that shapes half this
// codebase. ../infra/Caddyfile allows no 'unsafe-inline', so a style attribute
// is dropped by the browser with nothing reported by the build or the deploy.
func TestNoPageCarriesAnInlineStyle(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	me := members[0].ID

	// Populate first: an empty page has no computed values to get wrong, and
	// the progress bars and chart strokes are exactly what would want to be
	// inline styles.
	if err := store.SetState(ctx, me, books[0].ID, StateReading, UnitPages, 300); err != nil {
		t.Fatal(err)
	}
	if err := store.LogProgress(ctx, me, books[0].ID, 137); err != nil {
		t.Fatal(err)
	}
	if err := store.OpenRound(ctx, books[0].ID, "2026-12-01"); err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if err := store.SaveRanking(ctx, m.ID, []int64{3, 1, 4, 2, 5, 7, 6}); err != nil {
			t.Fatal(err)
		}
	}

	for _, path := range append(everyGET, "/login", "/signup") {
		_, w := follow(t, srv, get(t, srv, path, me), me)
		body := w.Body.String()
		if strings.Contains(body, "style=\"") {
			t.Errorf("GET %s contains a style attribute, which this CSP blocks", path)
		}
		if strings.Contains(body, "<style") {
			t.Errorf("GET %s contains a <style> block, which this CSP blocks", path)
		}
		// An inline handler is script-src from the browser's point of view.
		for _, attr := range []string{"onclick=", "onerror=", "onload=", "onsubmit="} {
			if strings.Contains(body, attr) {
				t.Errorf("GET %s contains %s, an inline handler this CSP blocks", path, attr)
			}
		}
		if got := w.Header().Get("Content-Security-Policy"); got != cspPolicy {
			t.Errorf("GET %s sent CSP %q, want the policy from infra/Caddyfile", path, got)
		}
	}
}

// TestNoPageShowsADoubleEscapedEntity.
//
// The help text is Go strings passed through the `para` func, so html/template
// escapes them — which turns an "&mdash;" written there into a literal
// "&mdash;" on screen. Raw markup in a template wants the entity and a para
// string wants the character, the two look identical in the source, and the
// only symptom is a stray word in a sentence nobody reads twice. This caught it
// once already.
// TestTheStartFormAsksEachUnitForItsOwnLength.
//
// "How many pages is your copy?" is the wrong question for two of the three
// units, and it used to be asked of all of them — prefilled with the
// catalogue's page count, so starting an audiobook offered to record it as 480
// chapters long. Each unit has its own group and its own field name now.
//
// Which group is VISIBLE is a :has() rule in app.css that Go cannot see. What
// Go can check is that all three are present for the stylesheet to choose
// between, that they are named apart, and that neither number is `required` —
// a required field that CSS has hidden makes the browser refuse to submit the
// form and report an error the member can neither see nor reach.
func TestTheStartFormAsksEachUnitForItsOwnLength(t *testing.T) {
	srv, _, members, books := newTestServer(t)
	me, book := members[0].ID, books[0].ID

	body := get(t, srv, fmt.Sprintf("/books/%d", book), me).Body.String()
	for _, want := range []string{
		`class="scale for-pages"`,
		`class="scale for-chapters"`,
		`class="scale for-percent fine"`,
		`name="edition_pages"`,
		`name="chapter_count"`,
		`class="stack start"`, // what the :has() rule hangs off
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the start form is missing %s", want)
		}
	}
	// Both numbers must be optional. Checked by slicing each input out of the
	// markup, because `required` appears elsewhere on the page legitimately.
	for _, id := range []string{`id="ed"`, `id="ch"`} {
		i := strings.Index(body, id)
		if i < 0 {
			t.Fatalf("no input %s on the page", id)
		}
		if tag := body[i:min(len(body), i+220)]; strings.Contains(tag[:strings.Index(tag, ">")], "required") {
			t.Errorf("input %s is required, so hiding it with CSS blocks the form\n%s", id, tag)
		}
	}
}

// TestAHiddenPageCountDoesNotBecomeAChapterCount.
//
// CSS hides the groups the member did not choose; it does not stop them being
// submitted. So a real browser posting this form sends the prefilled page count
// alongside the chapter count every time, and the handler has to read the one
// the unit asked for rather than whichever arrived first.
func TestAHiddenPageCountDoesNotBecomeAChapterCount(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	me := members[0].ID

	for _, c := range []struct {
		name  string
		unit  string
		want  int
		book  int64
		extra url.Values
	}{
		{"an audiobook ignores the page box", UnitChapters, 61, books[0].ID,
			url.Values{"edition_pages": {"480"}, "chapter_count": {"61"}}},
		{"a paperback ignores the chapter box", UnitPages, 480, books[1].ID,
			url.Values{"edition_pages": {"480"}, "chapter_count": {"61"}}},
		{"a Kindle is pinned at a hundred", UnitPercent, 100, books[2].ID,
			url.Values{"edition_pages": {"480"}, "chapter_count": {"61"}}},
	} {
		form := url.Values{"state": {StateReading}, "unit": {c.unit}}
		for k, v := range c.extra {
			form[k] = v
		}
		post(t, srv, fmt.Sprintf("/books/%d/state", c.book), form, me)

		entry, ok, err := store.ShelfFor(ctx, me, c.book)
		if err != nil || !ok {
			t.Fatalf("%s: ok=%v err=%v", c.name, ok, err)
		}
		if entry.EditionPages != c.want {
			t.Errorf("%s: recorded a length of %d, want %d", c.name, entry.EditionPages, c.want)
		}
	}
}

func TestNoPageShowsADoubleEscapedEntity(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	me, book := members[0].ID, books[0].ID

	// Every unit, because each one renders different copy.
	for _, u := range []struct {
		unit  string
		scale int
	}{{UnitPages, 300}, {UnitPercent, 0}, {UnitChapters, 61}} {
		if err := store.SetState(ctx, me, book, StateReading, u.unit, u.scale); err != nil {
			t.Fatal(err)
		}
		if err := store.LogProgress(ctx, me, book, 7); err != nil {
			t.Fatal(err)
		}
		// everyGET's own /books/1 is a book nobody has started, which renders
		// "Start it" and never the progress section — so the page under test
		// has to be the one actually being read.
		paths := append([]string{fmt.Sprintf("/books/%d", book)}, everyGET...)
		for _, path := range append(paths, "/login", "/signup") {
			_, w := follow(t, srv, get(t, srv, path, me), me)
			body := w.Body.String()
			for _, bad := range []string{"&amp;mdash;", "&amp;middot;", "&amp;nbsp;", "&amp;#"} {
				if strings.Contains(body, bad) {
					t.Errorf("GET %s as a %s reader renders %s, so the entity shows as text\n%s",
						path, u.unit, bad, excerpt(body, bad))
				}
			}
		}
	}
}

func TestChartRendersRealGeometry(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	book := books[0].ID

	if err := store.OpenRound(ctx, book, "2026-12-01"); err != nil {
		t.Fatal(err)
	}
	for i, m := range members {
		if err := store.SetState(ctx, m.ID, book, StateReading, UnitPages, 300+i*50); err != nil {
			t.Fatal(err)
		}
		if err := store.LogProgress(ctx, m.ID, book, 40+i*30); err != nil {
			t.Fatal(err)
		}
	}

	w := get(t, srv, "/round", members[0].ID)
	body := w.Body.String()

	if !strings.Contains(body, "<svg") {
		t.Fatal("the round page drew no chart")
	}
	if !strings.Contains(body, `class="series `) {
		t.Fatal("the chart has no series path")
	}
	// The three ways a chart silently vanishes.
	if strings.Contains(body, "NaN") {
		t.Error("the chart contains NaN; the browser would drop the whole path")
	}
	if strings.Contains(body, `d=""`) {
		t.Error("the chart contains an empty path")
	}
	if strings.Contains(body, "Inf") {
		t.Error("the chart contains an infinity")
	}
}

// --- the vault, over HTTP -------------------------------------------------

// TestSealedVerdictsNeverReachTheBrowser is the end-to-end half of the store's
// gating test. The store could be right and a handler still leak.
func TestSealedVerdictsNeverReachTheBrowser(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	book := books[0].ID

	const secret = "ABSOLUTELY-NOT-FOR-YOUR-EYES"
	// Everybody writes a verdict. Everybody but the last finishes.
	for i, m := range members {
		body := "bland thoughts"
		if i == 1 {
			body = secret
		}
		if err := store.SaveVerdict(ctx, m.ID, book, body); err != nil {
			t.Fatal(err)
		}
		if i < len(members)-1 {
			if err := store.SetState(ctx, m.ID, book, StateFinished, UnitPages, 0); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Member 0 is done and looking at the page; member 1's verdict must not be
	// on it, because member 2 has not finished.
	page := get(t, srv, fmt.Sprintf("/books/%d", book), members[0].ID).Body.String()
	if strings.Contains(page, secret) {
		t.Fatal("a sealed verdict was rendered to another member")
	}
	if !strings.Contains(page, "Sealed") {
		t.Error("the page does not say the book is sealed")
	}

	// The author can always see their own.
	own := get(t, srv, fmt.Sprintf("/books/%d", book), members[1].ID).Body.String()
	if !strings.Contains(own, secret) {
		t.Error("a member cannot see their own verdict while the book is sealed")
	}

	// The last member finishes, and it opens for everybody.
	if err := store.SetState(ctx, members[len(members)-1].ID, book, StateFinished, UnitPages, 0); err != nil {
		t.Fatal(err)
	}
	opened := get(t, srv, fmt.Sprintf("/books/%d", book), members[0].ID).Body.String()
	if !strings.Contains(opened, secret) {
		t.Fatal("the vault did not open once everybody had finished")
	}
}

// TestMarginaliaArriveInTheReadersOwnPageNumbers — the whole reason an anchor is
// a fraction and not a page number.
func TestMarginaliaArriveInTheReadersOwnPageNumbers(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	author, reader, book := members[0].ID, members[1].ID, books[0].ID

	// The author's copy is 200 pages; a note on their page 80 is 40% in.
	if err := store.SetState(ctx, author, book, StateReading, UnitPages, 200); err != nil {
		t.Fatal(err)
	}
	if err := store.AddMargin(ctx, author, book, pctOf(80, 200), "the bit with the horse"); err != nil {
		t.Fatal(err)
	}

	// The reader's copy is 300 pages. 40% of that is page 120.
	if err := store.SetState(ctx, reader, book, StateReading, UnitPages, 300); err != nil {
		t.Fatal(err)
	}

	// Behind the note: nothing.
	if err := store.LogProgress(ctx, reader, book, 117); err != nil { // 39%
		t.Fatal(err)
	}
	behind := get(t, srv, fmt.Sprintf("/books/%d", book), reader).Body.String()
	if strings.Contains(behind, "the bit with the horse") {
		t.Fatal("a note 40% in was shown to a reader 39% in")
	}
	if !strings.Contains(behind, "1 note further in") {
		t.Error("the reader was not told something was waiting ahead")
	}

	// Past it: visible, and in the reader's own pages.
	if err := store.LogProgress(ctx, reader, book, 123); err != nil { // 41%
		t.Fatal(err)
	}
	past := get(t, srv, fmt.Sprintf("/books/%d", book), reader).Body.String()
	if !strings.Contains(past, "the bit with the horse") {
		t.Fatal("a note 40% in was hidden from a reader 41% in")
	}
	if !strings.Contains(past, "p.120") {
		t.Errorf("the note is not anchored at the reader's page 120; "+
			"it must be translated out of the author's 200-page edition\n%s", excerpt(past, "p."))
	}
	if strings.Contains(past, "p.80") {
		t.Error("the note was shown at the author's page number instead of the reader's")
	}
}

// TestMarginaliaCrossBetweenAListenerAndAPageReader.
//
// The chapter unit earns its place only if it is a full citizen of the margins:
// an audiobook listener must be able to pin a note the others reach at the right
// place, and must meet theirs at the right chapter. The conversion is one
// subtraction in one place, so the way this breaks is silently, by a chapter.
func TestMarginaliaCrossBetweenAListenerAndAPageReader(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	listener, reader, book := members[0].ID, members[1].ID, books[0].ID

	// A recording in 20 chapters. She pins a note while in chapter 11 — ten
	// chapters behind her, so halfway.
	if err := store.SetState(ctx, listener, book, StateReading, UnitChapters, 20); err != nil {
		t.Fatal(err)
	}
	if err := store.LogProgress(ctx, listener, book, 11); err != nil {
		t.Fatal(err)
	}
	post(t, srv, fmt.Sprintf("/books/%d/notes", book), url.Values{
		"kind": {"margin"}, "page": {"11"}, "body": {"the bit with the horse"},
	}, listener)

	// A 300-page reader. Halfway is page 150.
	if err := store.SetState(ctx, reader, book, StateReading, UnitPages, 300); err != nil {
		t.Fatal(err)
	}
	if err := store.LogProgress(ctx, reader, book, 140); err != nil {
		t.Fatal(err)
	}
	if body := get(t, srv, fmt.Sprintf("/books/%d", book), reader).Body.String(); strings.Contains(body, "the bit with the horse") {
		t.Fatal("a note pinned in chapter 11 of 20 reached a reader 47% in")
	}
	if err := store.LogProgress(ctx, reader, book, 160); err != nil {
		t.Fatal(err)
	}
	past := get(t, srv, fmt.Sprintf("/books/%d", book), reader).Body.String()
	if !strings.Contains(past, "the bit with the horse") {
		t.Fatal("a note pinned in chapter 11 of 20 was hidden from a reader 53% in")
	}
	if !strings.Contains(past, "p.150") {
		t.Errorf("the listener's chapter 11 of 20 did not land at the reader's page 150\n%s",
			excerpt(past, "p."))
	}

	// And back the other way: the reader's own note on page 150, seen by the
	// listener, is a chapter and not a page.
	post(t, srv, fmt.Sprintf("/books/%d/notes", book), url.Values{
		"kind": {"margin"}, "page": {"150"}, "body": {"the bit with the rope"},
	}, reader)
	hers := get(t, srv, fmt.Sprintf("/books/%d", book), listener).Body.String()
	if !strings.Contains(hers, "the bit with the rope") {
		t.Fatal("a note on page 150 of 300 was hidden from a listener in chapter 11 of 20")
	}
	if !strings.Contains(hers, "ch.11") {
		t.Errorf("the reader's page 150 did not land at the listener's chapter 11\n%s",
			excerpt(hers, "ch."))
	}
	if strings.Contains(hers, "p.150") {
		t.Error("a listener was shown a page number, which her recording does not have")
	}
}

// TestAListenersProgressFormSpeaksInChapters walks the form she actually uses:
// pick chapters when starting, then log one. The whole feature is worthless if
// the page asks her for a page number.
func TestAListenersProgressFormSpeaksInChapters(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	me, book := members[0].ID, books[0].ID

	post(t, srv, fmt.Sprintf("/books/%d/state", book), url.Values{
		"state": {StateReading}, "unit": {UnitChapters}, "chapter_count": {"61"},
	}, me)
	entry, ok, err := store.ShelfFor(ctx, me, book)
	if err != nil || !ok {
		t.Fatalf("starting the book in chapters: ok=%v err=%v", ok, err)
	}
	if entry.Unit != UnitChapters || entry.EditionPages != 61 {
		t.Fatalf("started as unit=%q of %d, want chapters of 61", entry.Unit, entry.EditionPages)
	}

	post(t, srv, fmt.Sprintf("/books/%d/progress", book), url.Values{"page": {"12"}}, me)
	if page, err := store.LatestPage(ctx, me, book); err != nil || page != 11 {
		t.Fatalf("logging chapter 12 stored position %d, want 11 (err %v)", page, err)
	}

	body := get(t, srv, fmt.Sprintf("/books/%d", book), me).Body.String()
	if !strings.Contains(body, "chapter 12 of 61") {
		t.Errorf("the page does not say where she is\n%s", excerpt(body, "Reading"))
	}
	if strings.Contains(body, "page 12 of 61") {
		t.Error("a listener is being told she is on a page")
	}
	// The number in the box is the one she typed, so reloading and pressing Log
	// again does not move her.
	if !strings.Contains(body, `value="12"`) {
		t.Errorf("the progress field does not come back as chapter 12\n%s", excerpt(body, `id="pg"`))
	}
}

// --- placing a book, end to end -------------------------------------------

// TestFinishingABookLeadsStraightIntoPlacingIt walks the path that is the only
// reason any ranking ever gets built.
func TestFinishingABookLeadsStraightIntoPlacingIt(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	me := members[0].ID

	// Three books already ranked, so the fourth needs real comparisons.
	if err := store.SaveRanking(ctx, me, []int64{10, 20, 30}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetState(ctx, me, books[3].ID, StateReading, UnitPages, 300); err != nil {
		t.Fatal(err)
	}

	// Finish it over HTTP; the redirect chain must land on the duel.
	w := post(t, srv, "/books/4/state", url.Values{"state": {StateFinished}}, me)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("finishing returned %d, want a redirect", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "/place/4" {
		t.Fatalf("finishing redirected to %q, want /place/4", loc)
	}

	// Answer every duel by always preferring the new book, so it must end up
	// first. A cap on the loop catches a non-converging bracket.
	answered := 0
	for {
		page := get(t, srv, "/place/4", me)
		if page.Code == http.StatusSeeOther {
			break // settled, and redirected onwards
		}
		if page.Code != http.StatusOK {
			t.Fatalf("GET /place/4: %d", page.Code)
		}
		opponent := findValue(t, page.Body.String(), "loser")
		if opponent == "" {
			t.Fatal("the duel page offered no opponent")
		}
		if answered++; answered > 10 {
			t.Fatal("the insertion never settled")
		}
		w := post(t, srv, "/place/4", url.Values{"winner": {"4"}, "loser": {opponent}}, me)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("answering a duel returned %d", w.Code)
		}
	}

	if answered == 0 {
		t.Fatal("placing into a three-book list asked nothing")
	}
	if answered > comparisonsFor(3) {
		t.Fatalf("took %d comparisons, more than the bound of %d", answered, comparisonsFor(3))
	}

	order, err := store.Ranking(ctx, me)
	if err != nil {
		t.Fatal(err)
	}
	if len(order) != 4 {
		t.Fatalf("the list has %d books, want 4", len(order))
	}
	if order[0] != 4 {
		t.Fatalf("a book that beat everything landed at position %d, want 1 (list %v)",
			indexOf(order, 4)+1, order)
	}

	// With nothing left to place, the duel redirects to the finished list.
	dest, _ := follow(t, srv, get(t, srv, "/place/4", me), me)
	if dest != "/me" {
		t.Errorf("a settled placement led to %q, want /me", dest)
	}
}

// TestAForgedDuelIsIgnored — the bracket, not the form, decides which pair is
// open. Otherwise a stale tab could write a vote this insertion never asked
// about, which would then be replayed into an unrelated placement.
func TestAForgedDuelIsIgnored(t *testing.T) {
	srv, store, members, _ := newTestServer(t)
	ctx := context.Background()
	me := members[0].ID

	if err := store.SaveRanking(ctx, me, []int64{10, 20, 30}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetState(ctx, me, 4, StateFinished, UnitPages, 0); err != nil {
		t.Fatal(err)
	}

	// A pair that has nothing to do with placing book 4.
	w := post(t, srv, "/place/4", url.Values{"winner": {"77"}, "loser": {"88"}}, me)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("got %d, want a redirect back to the duel", w.Code)
	}
	votes, err := store.Votes(ctx, me)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range votes {
		if v.WinnerID == 77 || v.LoserID == 88 {
			t.Fatal("a forged pair was recorded as a vote")
		}
	}
	if len(votes) != 0 {
		t.Fatalf("recorded %d votes from a forged submission", len(votes))
	}
}

// TestRefinementRequiresBothBooksToBeRanked — a duel is an edit to an existing
// list, never a way to slip an unfinished book into it.
func TestRefinementRequiresBothBooksToBeRanked(t *testing.T) {
	srv, store, members, _ := newTestServer(t)
	ctx := context.Background()
	me := members[0].ID

	if err := store.SaveRanking(ctx, me, []int64{10, 20}); err != nil {
		t.Fatal(err)
	}
	post(t, srv, "/duel", url.Values{"winner": {"99"}, "loser": {"10"}}, me)

	order, err := store.Ranking(ctx, me)
	if err != nil {
		t.Fatal(err)
	}
	if len(order) != 2 || indexOf(order, 99) >= 0 {
		t.Fatalf("an unranked book got into the list: %v", order)
	}
}

func TestRefinementMovesTheWinner(t *testing.T) {
	srv, store, members, _ := newTestServer(t)
	ctx := context.Background()
	me := members[0].ID

	if err := store.SaveRanking(ctx, me, []int64{10, 20, 30}); err != nil {
		t.Fatal(err)
	}
	post(t, srv, "/duel", url.Values{"winner": {"30"}, "loser": {"10"}}, me)

	order, err := store.Ranking(ctx, me)
	if err != nil {
		t.Fatal(err)
	}
	if order[0] != 30 {
		t.Fatalf("after winning against the top book, the list is %v", order)
	}
}

// --- auth -----------------------------------------------------------------

func TestUnauthenticatedGetsSentToLogin(t *testing.T) {
	srv, _, _, _ := newTestServer(t)
	for _, path := range everyGET {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusSeeOther {
			t.Errorf("GET %s with no cookie: %d, want 303", path, w.Code)
		}
		if loc := w.Header().Get("Location"); loc != "/login" {
			t.Errorf("GET %s redirected to %q", path, loc)
		}
	}
}

// form posts an unauthenticated form, the way the login and sign-up pages do.
func form(t *testing.T, srv *Server, target string, values url.Values) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(w, r)
	return w
}

// TestSignupNeedsTheInviteCode. Without this gate the app is open to anybody who
// finds the URL — and an account that never finishes a book seals every
// discussion the club has from then on, so a stranger is not merely noise.
func TestSignupNeedsTheInviteCode(t *testing.T) {
	srv, store, _, _ := newTestServer(t)

	for _, bad := range []string{"", "open-sesam", "OPEN-SESAME", "guess"} {
		w := form(t, srv, "/signup", url.Values{
			"invite": {bad}, "name": {"Intruder"}, "password": {"correct horse"},
		})
		if w.Code != http.StatusUnauthorized {
			t.Errorf("invite %q returned %d, want 401", bad, w.Code)
		}
	}
	if m, err := store.MemberByName(context.Background(), "Intruder"); err != nil || m != nil {
		t.Fatal("an account was created without the invite code")
	}

	// The right code lets somebody in, signed straight in.
	w := form(t, srv, "/signup", url.Values{
		"invite": {testInvite}, "name": {"Nils"}, "password": {"correct horse"},
	})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("a valid signup returned %d\n%s", w.Code, truncate(w.Body.String()))
	}
	member, err := store.MemberByName(context.Background(), "Nils")
	if err != nil || member == nil {
		t.Fatal("the account was not created")
	}
	if member.PasswordHash == "" || strings.Contains(member.PasswordHash, "correct horse") {
		t.Fatal("the password was not hashed")
	}
	if !VerifyPassword(member.PasswordHash, "correct horse") {
		t.Fatal("the stored hash does not verify the password that set it")
	}
	var signedIn bool
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			signedIn = true
		}
	}
	if !signedIn {
		t.Error("signing up did not sign the new member in")
	}
}

// TestSignupChecksTheInviteBeforeTheName, or the page becomes a way to ask
// "is there a member called X?" without knowing the code at all.
func TestSignupChecksTheInviteBeforeTheName(t *testing.T) {
	srv, _, members, _ := newTestServer(t)

	taken := form(t, srv, "/signup", url.Values{
		"invite": {"wrong"}, "name": {members[0].Name}, "password": {"correct horse"},
	}).Body.String()
	free := form(t, srv, "/signup", url.Values{
		"invite": {"wrong"}, "name": {"NobodyAtAll"}, "password": {"correct horse"},
	}).Body.String()

	if strings.Contains(taken, "taken") {
		t.Fatal("a wrong invite code still revealed that a name was taken")
	}
	if !strings.Contains(taken, "invite") || !strings.Contains(free, "invite") {
		t.Fatal("the rejection does not mention the invite code")
	}
}

func TestSignupRefusesAShortPasswordAndATakenName(t *testing.T) {
	srv, _, members, _ := newTestServer(t)

	w := form(t, srv, "/signup", url.Values{
		"invite": {testInvite}, "name": {"Nils"}, "password": {"short"},
	})
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "8 characters") {
		t.Errorf("a short password returned %d", w.Code)
	}

	w = form(t, srv, "/signup", url.Values{
		"invite": {testInvite}, "name": {strings.ToLower(members[0].Name)}, "password": {"correct horse"},
	})
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "taken") {
		t.Errorf("a taken name returned %d: %s", w.Code, truncate(w.Body.String()))
	}
}

func TestLoginWorksAfterSigningUp(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	form(t, srv, "/signup", url.Values{
		"invite": {testInvite}, "name": {"Nils"}, "password": {"correct horse"},
	})

	if w := form(t, srv, "/login", url.Values{"name": {"nils"}, "password": {"correct horse"}}); w.Code != http.StatusSeeOther {
		t.Errorf("case-insensitive login returned %d, want 303", w.Code)
	}
	if w := form(t, srv, "/login", url.Values{"name": {"Nils"}, "password": {"wrong"}}); w.Code != http.StatusUnauthorized {
		t.Errorf("a wrong password returned %d, want 401", w.Code)
	}
}

// TestTheLoginPageDoesNotPublishTheRoster.
func TestTheLoginPageDoesNotPublishTheRoster(t *testing.T) {
	srv, _, members, _ := newTestServer(t)

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/login", nil))
	body := w.Body.String()
	for _, m := range members {
		if strings.Contains(body, m.Name) {
			t.Fatalf("the login page names %s, so anybody who loads it learns the roster", m.Name)
		}
	}
}

func TestAnUnknownNameLooksExactlyLikeAWrongPassword(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	form(t, srv, "/signup", url.Values{
		"invite": {testInvite}, "name": {"Nils"}, "password": {"correct horse"},
	})

	known := form(t, srv, "/login", url.Values{"name": {"Nils"}, "password": {"wrong"}})
	unknown := form(t, srv, "/login", url.Values{"name": {"NobodyAtAll"}, "password": {"wrong"}})

	if known.Code != unknown.Code {
		t.Errorf("status differs: %d for a real name, %d for an unknown one", known.Code, unknown.Code)
	}
	if !strings.Contains(unknown.Body.String(), "wrong name or password") {
		t.Error("an unknown name produced a different message, which reveals the roster")
	}
}

// TestLeavingTheClubNeedsTheNameTyped, and then really does remove them.
func TestLeavingTheClubNeedsTheNameTyped(t *testing.T) {
	srv, store, members, _ := newTestServer(t)
	ctx := context.Background()
	me := members[0]

	if w := post(t, srv, "/account/leave", url.Values{"confirm": {"something else"}}, me.ID); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("leaving without typing the name returned %d, want 422", w.Code)
	}
	if n, _ := store.MemberCount(ctx); n != len(members) {
		t.Fatal("the member was removed without confirming")
	}

	w := post(t, srv, "/account/leave", url.Values{"confirm": {strings.ToLower(me.Name)}}, me.ID)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("leaving returned %d", w.Code)
	}
	if n, _ := store.MemberCount(ctx); n != len(members)-1 {
		t.Fatalf("the club still has %d members", n)
	}
	// Their cookie is dead, even though it is still validly signed.
	if got := get(t, srv, "/", me.ID); got.Code != http.StatusSeeOther {
		t.Errorf("a departed member's session still works: %d", got.Code)
	}
}

func TestSessionCookieCannotBeForged(t *testing.T) {
	srv, _, members, _ := newTestServer(t)

	for _, value := range []string{
		"1.9999999999.deadbeef", // bad signature
		"1.9999999999",          // missing signature
		"garbage",               // not even shaped right
		srv.auth.sign(members[0].ID, time.Now().Add(-time.Hour)), // expired
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: value})
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther {
			t.Errorf("cookie %q was accepted (%d)", value, w.Code)
		}
	}
}

// TestAStaleMemberIdIsSentBackToLogin — a re-seeded database reassigns ids, and
// the alternative to this check is rendering a stranger's shelf.
func TestAStaleMemberIdIsSentBackToLogin(t *testing.T) {
	srv, _, _, _ := newTestServer(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: srv.auth.sign(9999, time.Now().Add(time.Hour))})
	srv.ServeHTTP(w, r)

	if w.Code != http.StatusSeeOther {
		t.Fatalf("a validly signed cookie for a missing member returned %d", w.Code)
	}
	// And the dead cookie is cleared rather than left to redirect forever.
	var cleared bool
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Error("the stale cookie was not cleared")
	}
}

func TestPasswordHashesAreSaltedPerMember(t *testing.T) {
	a, err := HashPassword("same password")
	if err != nil {
		t.Fatal(err)
	}
	b, err := HashPassword("same password")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two hashes of one password are identical, so there is no salt")
	}
	if !VerifyPassword(a, "same password") || !VerifyPassword(b, "same password") {
		t.Fatal("a hash does not verify its own password")
	}
	if VerifyPassword(a, "Same password") {
		t.Fatal("verification is case insensitive")
	}
	// Garbage must be rejected rather than panic.
	for _, bad := range []string{"", "not-a-hash", "argon2id$x$y$z$q$w", "argon2id$1$1$1$!!$!!"} {
		if VerifyPassword(bad, "anything") {
			t.Errorf("a malformed hash %q verified", bad)
		}
	}
}

// --- validation -----------------------------------------------------------

// TestPermanentlyInvalidInputIs422, so a client can tell "never going to work"
// from "try again later".
func TestPermanentlyInvalidInputIs422(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	me := members[0].ID
	if err := store.SetState(context.Background(), me, books[0].ID, StateReading, UnitPages, 300); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		path string
		form url.Values
	}{
		{fmt.Sprintf("/books/%d/state", books[0].ID), url.Values{"state": {"pondering"}}},
		{fmt.Sprintf("/books/%d/progress", books[0].ID), url.Values{"page": {"99999"}}},
		{fmt.Sprintf("/books/%d/notes", books[0].ID), url.Values{"kind": {"verdict"}, "body": {"   "}}},
		{fmt.Sprintf("/books/%d/notes", books[0].ID), url.Values{"kind": {"interpretive dance"}, "body": {"x"}}},
		{"/round", url.Values{"book_id": {"1"}, "target_on": {"whenever"}}},
	}
	for _, tc := range cases {
		w := post(t, srv, tc.path, tc.form, me)
		if w.Code != http.StatusUnprocessableEntity {
			t.Errorf("POST %s %v returned %d, want 422", tc.path, tc.form, w.Code)
		}
	}
}

func TestUnknownBookIs404(t *testing.T) {
	srv, _, members, _ := newTestServer(t)
	for _, path := range []string{"/books/999", "/books/0", "/books/nonsense"} {
		w := get(t, srv, path, members[0].ID)
		if w.Code != http.StatusNotFound {
			t.Errorf("GET %s returned %d, want 404", path, w.Code)
		}
	}
}

func TestHealthzNeedsNoCookie(t *testing.T) {
	srv, _, _, _ := newTestServer(t)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK || w.Body.String() != "ok" {
		t.Fatalf("healthz: %d %q", w.Code, w.Body.String())
	}
}

func TestStaticAssetsAreServedAndVersioned(t *testing.T) {
	srv, _, members, _ := newTestServer(t)

	if srv.assetVer == "" {
		t.Fatal("no asset version was computed, so caches will never bust")
	}
	page := get(t, srv, "/", members[0].ID).Body.String()
	if !strings.Contains(page, "app.css?v="+srv.assetVer) {
		t.Error("the stylesheet link is not cache-busted")
	}

	for _, path := range []string{"/static/app.css", "/static/app.js", "/robots.txt"} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("GET %s: %d", path, w.Code)
		}
		// Short, because these are busted by the ?v= query string instead.
		if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "max-age=300") {
			t.Errorf("GET %s sent Cache-Control %q", path, cc)
		}
	}

	// Covers are content-addressed by book id and never change, so they get a
	// long life. This caught a prefix bug: cacheStatic wraps the OUTSIDE of
	// StripPrefix, so it sees the full "/static/covers/..." path.
	for id := range srv.covers {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/static/covers/%03d.jpg", id), nil))
		if w.Code != http.StatusOK {
			t.Fatalf("a cover the server says exists returned %d", w.Code)
		}
		if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("covers sent Cache-Control %q, want a long immutable life", cc)
		}
		break
	}
}

// TestMissingCoversFallBackToATile — the covers directory may legitimately be
// empty, and a hundred broken images is not an acceptable shelf.
func TestMissingCoversFallBackToATile(t *testing.T) {
	srv, _, members, _ := newTestServer(t)
	page := get(t, srv, "/", members[0].ID).Body.String()

	for id := range srv.covers {
		_ = id
		t.Skip("covers are present in this checkout, so the fallback is not exercised")
	}
	if !strings.Contains(page, "nocover") {
		t.Error("no cover files exist but the shelf rendered no fallback tiles")
	}
	if strings.Contains(page, "<img class=\"cover") {
		t.Error("the shelf linked cover images that do not exist")
	}
}

// --- helpers --------------------------------------------------------------

// findValue pulls the first value of a named hidden input out of rendered HTML.
func findValue(t *testing.T, body, name string) string {
	t.Helper()
	marker := `name="` + name + `" value="`
	i := strings.Index(body, marker)
	if i < 0 {
		return ""
	}
	rest := body[i+len(marker):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		return ""
	}
	return rest[:j]
}

func truncate(s string) string {
	if len(s) > 600 {
		return s[:600] + "..."
	}
	return s
}

// excerpt gives the surroundings of a marker, for a readable failure message.
func excerpt(body, marker string) string {
	i := strings.Index(body, marker)
	if i < 0 {
		return "(not found)"
	}
	start := max(0, i-120)
	end := min(len(body), i+120)
	return body[start:end]
}

// TestTheRoundPickerIsUsableWithoutJavaScript.
//
// The search box above the listbox is an enhancement; this is the part that has
// to work on its own. The option text must lead with the TITLE, because a
// browser's built-in type-ahead matches the start of the option text — when that
// was the rank number, typing anything walked towards "100. Hard Times" instead
// of towards a book.
func TestTheRoundPickerIsUsableWithoutJavaScript(t *testing.T) {
	srv, _, members, _ := newTestServer(t)
	body := get(t, srv, "/round", members[0].ID).Body.String()

	// A listbox, not a dropdown: a <select> closes the moment you type.
	if !strings.Contains(body, `<select id="bk" name="book_id" size=`) {
		t.Error("the book picker is not a sized listbox")
	}

	opts := regexp.MustCompile(`<option value="(\d+)" data-search="([^"]*)">([^<]*)</option>`).
		FindAllStringSubmatch(body, -1)
	if len(opts) != 100 {
		t.Fatalf("the picker offers %d books, want 100", len(opts))
	}

	for _, o := range opts {
		value, search, label := o[1], o[2], strings.TrimSpace(o[3])
		if label == "" || value == "" {
			t.Fatalf("empty option: %q = %q", value, label)
		}
		// The label must not start with a digit, or type-ahead is broken again.
		if label[0] >= '0' && label[0] <= '9' {
			t.Fatalf("option %q starts with a digit; type-ahead will match the rank, not the title", label)
		}
		// data-search is what the filter matches on, and it must carry the
		// author too — "austen" is a thing somebody will type.
		if !strings.Contains(search, " ") {
			t.Errorf("option %q has no author in data-search", label)
		}
	}

	// Spot-check one everybody knows.
	if !strings.Contains(body, `data-search="Pride and Prejudice Jane Austen"`) {
		t.Error("Pride and Prejudice is not searchable by its author")
	}
}

// TestEverySectionExplainsItself.
//
// The "?" explainers are the only documentation most members will ever read, so
// a page quietly losing one should fail here rather than in a conversation six
// months from now. It also catches the easy mistake of calling the help partial
// with no paragraphs, which renders an empty box.
func TestEverySectionExplainsItself(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	me := members[0].ID

	// Populate enough that the conditional sections actually render.
	if err := store.SetState(ctx, me, books[0].ID, StateReading, UnitPages, 300); err != nil {
		t.Fatal(err)
	}
	if err := store.OpenRound(ctx, books[0].ID, "2026-12-01"); err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if err := store.SaveRanking(ctx, m.ID, []int64{3, 1, 4, 2, 5, 7, 6}); err != nil {
			t.Fatal(err)
		}
	}

	for _, path := range []string{"/", "/books/1", "/me", "/ours", "/taste", "/round", "/duel", "/account"} {
		_, w := follow(t, srv, get(t, srv, path, me), me)
		body := w.Body.String()

		if !strings.Contains(body, `<details class="help">`) {
			t.Errorf("GET %s has no \"?\" explainer", path)
			continue
		}
		// Every explainer must actually say something.
		for _, chunk := range strings.Split(body, `<div class="help-body">`)[1:] {
			text := chunk[:min(len(chunk), 400)]
			if !strings.Contains(text, "<p>") {
				t.Errorf("GET %s has an explainer with no paragraphs", path)
			}
			if strings.Contains(text, "<p></p>") {
				t.Errorf("GET %s has an empty explainer paragraph", path)
			}
		}
		// The bare "?" is not a label; a screen reader needs the hidden text.
		if !strings.Contains(body, `<span class="vh">`) {
			t.Errorf("GET %s has an unlabelled \"?\" control", path)
		}
	}
}

// TestTheShelfSearchWorksWithoutJavaScript.
//
// It is a real GET form answered by the server, so it works with scripts off
// and a filtered shelf is a URL you can send somebody. app.js filters the same
// tiles live on top of that; this is the half that has to stand alone.
func TestTheShelfSearchWorksWithoutJavaScript(t *testing.T) {
	srv, _, members, _ := newTestServer(t)
	me := members[0].ID

	count := func(body string) int {
		return strings.Count(body, `<li class="tile`)
	}
	shown := func(body string) int {
		return count(body) - strings.Count(body, ` hidden>`)
	}

	all := get(t, srv, "/", me).Body.String()
	if count(all) != 100 {
		t.Fatalf("the unfiltered shelf has %d tiles, want 100", count(all))
	}
	if shown(all) != 100 {
		t.Fatalf("%d tiles shown with no search, want 100", shown(all))
	}

	cases := []struct {
		q    string
		want int
		must string
	}{
		{"austen", 3, "Pride and Prejudice"}, // Pride, Persuasion, Sense and Sensibility
		{"gatsby", 1, "The Great Gatsby"},
		{"austen pers", 1, "Persuasion"},            // every word must match
		{"GATSBY", 1, "The Great Gatsby"},           // case-insensitive
		{"mockingbird", 1, "To Kill a Mockingbird"}, // substring, not prefix
		{"zzzznope", 0, ""},
	}
	for _, tc := range cases {
		body := get(t, srv, "/?q="+url.QueryEscape(tc.q), me).Body.String()

		// Every tile is still rendered — the excluded ones carry `hidden`, so
		// app.js can reveal them again without a round trip.
		if count(body) != 100 {
			t.Errorf("%q: %d tiles rendered, want all 100", tc.q, count(body))
		}
		if got := shown(body); got != tc.want {
			t.Errorf("%q: %d tiles shown, want %d", tc.q, got, tc.want)
		}
		if tc.must != "" && !strings.Contains(body, tc.must) {
			t.Errorf("%q: %s is missing", tc.q, tc.must)
		}
		if tc.want == 0 && !strings.Contains(body, "Nothing matches that") {
			t.Errorf("%q: no empty-result message", tc.q)
		}
		// The box keeps what was typed, so the form round-trips.
		if !strings.Contains(body, `value="`+tc.q+`"`) {
			t.Errorf("%q: the search box did not keep the query", tc.q)
		}
	}

	// The counts above the grid describe the whole shelf, not the filtered view
	// — "12 finished" changing because you typed would be nonsense.
	filtered := get(t, srv, "/?q=austen", me).Body.String()
	if !strings.Contains(filtered, "100 to go") {
		t.Error("the shelf counts changed when a search was applied")
	}
}

// TestPercentReadersSeeNoPageNumbers, anywhere on the book page.
func TestPercentReadersSeeNoPageNumbers(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	kindle, paper, book := members[0].ID, members[1].ID, books[0].ID

	// Somebody on paper leaves a note 40% in.
	if err := store.SetState(ctx, paper, book, StateReading, UnitPages, 300); err != nil {
		t.Fatal(err)
	}
	if err := store.AddMargin(ctx, paper, book, 40, "the bit with the horse"); err != nil {
		t.Fatal(err)
	}

	if err := store.SetState(ctx, kindle, book, StateReading, UnitPercent, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.LogProgress(ctx, kindle, book, 60); err != nil {
		t.Fatal(err)
	}

	body := get(t, srv, fmt.Sprintf("/books/%d", book), kindle).Body.String()

	if !strings.Contains(body, "60% through") {
		t.Errorf("the status line does not read as a percentage")
	}
	if strings.Contains(body, "page 60 of") {
		t.Error("a percent reader was shown a page number")
	}
	// The note arrives at 40 — which for them is the percentage, not a page.
	if !strings.Contains(body, ">40%<") {
		t.Error("the margin note is not anchored as a percentage")
	}
	if strings.Contains(body, "p.40") {
		t.Error("the margin note was labelled with a page number")
	}
	// Their input is capped at 100, not at a page count.
	if !strings.Contains(body, `max="100"`) {
		t.Error("the progress field is not capped at 100%")
	}

	// And the paper reader still sees pages for the same book.
	paperBody := get(t, srv, fmt.Sprintf("/books/%d", book), paper).Body.String()
	if !strings.Contains(paperBody, "of 300") {
		t.Error("the paper reader lost their page count")
	}
}

// TestTheManifestIsServedAsAManifest — served as text/plain the manifest is
// discarded under X-Content-Type-Options: nosniff, and the only symptom is a
// home screen icon that never appears: the build is happy and the deploy is
// happy.
//
// This is only a real guard because routes() sets the header itself. Left to
// the mime table it would be a reassuring one: the golang image is Debian and
// carries /etc/mime.types, which knows this type, while the `scratch` runtime
// image carries nothing — so the test would pass either way and only
// production would be wrong.
func TestTheManifestIsServedAsAManifest(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	w := httptest.NewRecorder()
	// Deliberately no session cookie. A browser fetches the manifest without
	// credentials, so it must sit outside requireMember.
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/static/site.webmanifest", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET the manifest with no cookie: %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/manifest+json") {
		t.Fatalf("the manifest went out as %q, which nosniff makes the browser throw away", ct)
	}

	var m struct {
		Name     string `json:"name"`
		StartURL string `json:"start_url"`
		Display  string `json:"display"`
		Icons    []struct {
			Src     string `json:"src"`
			Type    string `json:"type"`
			Purpose string `json:"purpose"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("the manifest is not valid JSON: %v", err)
	}
	if m.Display != "standalone" {
		t.Errorf("display is %q; standalone is what drops the browser chrome on a home screen launch", m.Display)
	}
	if m.Name == "" || m.StartURL == "" {
		t.Error("a manifest without a name and a start_url is not installable")
	}

	// Every icon it names has to actually be in the binary. The manifest is a
	// list of paths nothing else checks.
	var maskable bool
	for _, ic := range m.Icons {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, ic.Src, nil))
		if w.Code != http.StatusOK {
			t.Errorf("the manifest names %s, which the server returns %d for", ic.Src, w.Code)
			continue
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, ic.Type) {
			t.Errorf("the manifest calls %s a %s; it is served as %q", ic.Src, ic.Type, ct)
		}
		if ic.Purpose == "maskable" {
			maskable = true
		}
	}
	if !maskable {
		t.Error("no maskable icon: an Android launcher crops the artwork to its own shape")
	}
}

// TestThePageOffersAHomeScreenIcon — iOS will not accept an SVG for a touch
// icon and prefers this declaration over anything in the manifest, so losing it
// means Add to Home Screen falls back to a screenshot of the page.
func TestThePageOffersAHomeScreenIcon(t *testing.T) {
	srv, _, _, _ := newTestServer(t)

	w := httptest.NewRecorder()
	// The login page, because that is where somebody who has not signed in yet
	// would add the app to their home screen from.
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/login", nil))
	page := w.Body.String()

	touch := regexp.MustCompile(`<link rel="apple-touch-icon" href="([^"]+)"`).FindStringSubmatch(page)
	if touch == nil {
		t.Fatal("no apple-touch-icon declared")
	}
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, touch[1], nil))
	if w.Code != http.StatusOK {
		t.Errorf("the page points at %s, which the server returns %d for", touch[1], w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/png") {
		t.Errorf("the touch icon is served as %q; iOS wants a PNG", ct)
	}

	if !strings.Contains(page, `<link rel="manifest"`) {
		t.Error("no manifest link, so nothing launches standalone")
	}
	// Two of them, because the app follows the system scheme and a manifest
	// carries only one colour. This paints the status bar.
	for _, scheme := range []string{"light", "dark"} {
		want := `name="theme-color" media="(prefers-color-scheme: ` + scheme + `)"`
		if !strings.Contains(page, want) {
			t.Errorf("no theme-color for the %s scheme", scheme)
		}
	}
}

// readingStrip cuts the "Reading now" section out of a page, so a test can
// assert about it without matching the hundred book links around it on the
// shelf.
func readingStrip(t *testing.T, body string) string {
	t.Helper()
	const open = `<section class="now panel">`
	start := strings.Index(body, open)
	if start < 0 {
		return ""
	}
	rest := body[start:]
	end := strings.Index(rest, "</section>")
	if end < 0 {
		t.Fatal("the Reading now strip is never closed")
	}
	return rest[:end]
}

// TestTheBookYouAreReadingIsOneTapAway — before this strip the only routes to
// the book somebody actually had open were the round page and a search through
// a hundred covers. It is on the shelf and on My list because those are the two
// pages the header links to.
func TestTheBookYouAreReadingIsOneTapAway(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	me := members[0].ID

	// Nothing open yet: the strip must not render as an empty box.
	for _, path := range []string{"/", "/me"} {
		if strip := readingStrip(t, get(t, srv, path, me).Body.String()); strip != "" {
			t.Errorf("GET %s renders a Reading now strip with nothing in it", path)
		}
	}

	if err := store.SetState(ctx, me, books[0].ID, StateReading, UnitPages, 300); err != nil {
		t.Fatal(err)
	}
	if err := store.LogProgress(ctx, me, books[0].ID, 120); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/", "/me"} {
		strip := readingStrip(t, get(t, srv, path, me).Body.String())
		if strip == "" {
			t.Errorf("GET %s has no Reading now strip for an open book", path)
			continue
		}
		if want := fmt.Sprintf(`href="/books/%d"`, books[0].ID); !strings.Contains(strip, want) {
			t.Errorf("GET %s: the strip does not link to the open book", path)
		}
		// In their own edition's pages, not a percentage: this member reads on
		// paper and said how long their copy is.
		if !strings.Contains(strip, "p.120 of 300") {
			t.Errorf("GET %s: the strip does not say where they are: %s", path, strip)
		}
	}

	// A book that is finished is no longer open, and drops out.
	if err := store.SetState(ctx, me, books[0].ID, StateFinished, UnitPages, 300); err != nil {
		t.Fatal(err)
	}
	if strip := readingStrip(t, get(t, srv, "/me", me).Body.String()); strip != "" {
		t.Error("a finished book is still in the Reading now strip")
	}
}

// TestTheReadingNowStripKeepsItsOrder — the viewer's shelf is a map, and
// ranging over it straight into the view would deal the strip a different order
// on every reload for anybody reading more than one book.
func TestTheReadingNowStripKeepsItsOrder(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	me := members[0].ID

	// Three open books, deliberately not in id order by how far along they are.
	for _, b := range []struct {
		book int
		page int
	}{{0, 30}, {1, 240}, {2, 150}} {
		if err := store.SetState(ctx, me, books[b.book].ID, StateReading, UnitPages, 300); err != nil {
			t.Fatal(err)
		}
		if err := store.LogProgress(ctx, me, books[b.book].ID, b.page); err != nil {
			t.Fatal(err)
		}
	}

	first := readingStrip(t, get(t, srv, "/me", me).Body.String())
	if first == "" {
		t.Fatal("no Reading now strip")
	}
	for i := 0; i < 8; i++ {
		if again := readingStrip(t, get(t, srv, "/me", me).Body.String()); again != first {
			t.Fatal("the strip came back in a different order on a second request")
		}
	}

	// Furthest along first, so the one most likely to be picked up is on top.
	want := []string{books[1].Title, books[2].Title, books[0].Title}
	at := -1
	for _, title := range want {
		i := strings.Index(first, title)
		if i < 0 {
			t.Fatalf("%q is open but not in the strip", title)
		}
		if i < at {
			t.Errorf("%q is out of order: the strip should run furthest-along first", title)
		}
		at = i
	}
}

// TestSigningOutIsReachableFromTheAccountPage — under 40rem app.css hides the
// header's sign-out button, because six nav items, a name and a button do not
// fit on one line at 390px. The account page is where it lives instead, and the
// name in the header links there.
func TestSigningOutIsReachableFromTheAccountPage(t *testing.T) {
	srv, _, members, _ := newTestServer(t)

	body := get(t, srv, "/account", members[0].ID).Body.String()
	if !strings.Contains(body, `action="/logout"`) {
		t.Error("no way to sign out from the account page, and the phone header has none either")
	}
}

// between returns what sits after `from` and before the next `to`.
func between(s, from, to string) string {
	i := strings.Index(s, from)
	if i < 0 {
		return ""
	}
	rest := s[i+len(from):]
	j := strings.Index(rest, to)
	if j < 0 {
		return rest
	}
	return rest[:j]
}

// TestFinishingIsNotTheProgressFormsSubmitButton — a real member ended a book
// she was a quarter of the way through, because the only orange button on the
// page was "I've finished" sitting two lines under an unstyled "Log it", and
// it read as the submit for the progress form above it.
//
// So: the control pressed every few days carries the emphasis, and the one
// pressed once per book is behind a disclosure. A finish leads straight into
// placing the book in a ranking and there is no way back from it, which is why
// the distance matters more than the styling does.
func TestFinishingIsNotTheProgressFormsSubmitButton(t *testing.T) {
	srv, store, members, books := newTestServer(t)
	ctx := context.Background()
	me := members[0].ID
	book := books[0].ID

	if err := store.SetState(ctx, me, book, StateReading, UnitPercent, 0); err != nil {
		t.Fatal(err)
	}
	body := get(t, srv, fmt.Sprintf("/books/%d", book), me).Body.String()

	progress := between(body, fmt.Sprintf(`action="/books/%d/progress"`, book), "</form>")
	if progress == "" {
		t.Fatal("no progress form on a book being read")
	}
	if !strings.Contains(progress, `class="primary"`) {
		t.Error("logging progress is not the prominent action on the page")
	}

	finish := strings.Index(body, `name="state" value="finished"`)
	if finish < 0 {
		t.Fatal("no way to finish the book at all")
	}
	disclosure := strings.Index(body, `<details class="done">`)
	if disclosure < 0 || disclosure > finish {
		t.Error("finishing is not behind a disclosure, so a stray tap reaches it")
	}
	// And it must not be dressed as the page's main action once opened.
	if form := between(body[finish:], ">", "</form>"); strings.Contains(form, "primary") {
		t.Error("the finish button is styled as the primary action again")
	}
	// The two must not be adjacent: anything between them is what stops a
	// reach for "Log it" landing on "I've finished".
	if finish < strings.Index(body, fmt.Sprintf(`action="/books/%d/progress"`, book)) {
		t.Error("finishing comes before logging progress on the page")
	}
}
