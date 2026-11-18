package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"math/rand"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// cspPolicy is byte-identical to the Content-Security-Policy that
// ../infra/Caddyfile sets for this host.
//
// The app sends it itself so that a violation — an inline style, a style
// attribute, a CDN font — fails under `go run .` instead of only in production,
// where it is invisible to the build, invisible to the deploy, and visible only
// in somebody else's browser console. If the two strings ever drift the browser
// enforces their intersection, which makes the policy stricter and never
// looser, but keep them identical anyway.
const cspPolicy = "default-src 'self'; img-src 'self' data:; object-src 'none'; " +
	"base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

type Server struct {
	store   *Store
	auth    *Auth
	log     *slog.Logger
	loc     *time.Location
	sendCSP bool

	assetVer string
	covers   map[int64]bool // which books actually have a cover file

	tmpl map[string]*template.Template
	mux  *http.ServeMux
}

func NewServer(store *Store, auth *Auth, log *slog.Logger, loc *time.Location, sendCSP bool) (*Server, error) {
	s := &Server{store: store, auth: auth, log: log, loc: loc, sendCSP: sendCSP}
	if err := s.parseTemplates(); err != nil {
		return nil, err
	}
	s.assetVer = assetVersion(staticFS)
	s.covers = findCovers(staticFS)
	s.routes()
	return s, nil
}

// ServeHTTP sets the policy before the mux rather than wrapping a handler, so
// it covers everything including the static file server and every 404.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.sendCSP {
		w.Header().Set("Content-Security-Policy", cspPolicy)
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	mux := http.NewServeMux()

	// --- public -----------------------------------------------------------
	mux.HandleFunc("GET /login", s.getLogin)
	mux.HandleFunc("POST /login", s.postLogin)
	mux.HandleFunc("GET /signup", s.getSignup)
	mux.HandleFunc("POST /signup", s.postSignup)
	mux.HandleFunc("POST /logout", s.postLogout)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	})

	static, _ := fs.Sub(staticFS, "static")
	files := http.FileServer(http.FS(static))
	mux.Handle("GET /static/", cacheStatic(http.StripPrefix("/static/", files)))

	// The manifest names its own content type rather than leaving it to the
	// mime table, which does not know .webmanifest: Go's builtin list has no
	// entry, and the runtime image is `scratch`, so there is no
	// /etc/mime.types behind it either. Served as text/plain it is discarded
	// under the nosniff header above, and the only symptom is a home screen
	// icon that never appears.
	//
	// Setting it here rather than registering the extension is deliberate.
	// mime.AddExtensionType would work, but the mime table is ambient: the
	// golang image is Debian and DOES carry /etc/mime.types with this type in
	// it, so a test would resolve the right answer whether the app registered
	// anything or not, and only production would be wrong. This way every
	// environment agrees and TestTheManifestIsServedAsAManifest is a real
	// guard. An explicit pattern beats the /static/ prefix in the mux, and
	// http.ServeContent leaves a Content-Type that is already set alone.
	mux.Handle("GET /static/site.webmanifest", cacheStatic(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/manifest+json")
			http.StripPrefix("/static/", files).ServeHTTP(w, r)
		})))
	mux.Handle("GET /robots.txt", cacheStatic(files))

	// --- members only -----------------------------------------------------
	mux.Handle("GET /{$}", s.requireMember(http.HandlerFunc(s.getShelf)))
	mux.Handle("GET /books/{id}", s.requireMember(http.HandlerFunc(s.getBook)))
	mux.Handle("POST /books/{id}/state", s.requireMember(http.HandlerFunc(s.postState)))
	mux.Handle("POST /books/{id}/progress", s.requireMember(http.HandlerFunc(s.postProgress)))
	mux.Handle("POST /books/{id}/notes", s.requireMember(http.HandlerFunc(s.postNote)))

	mux.Handle("GET /place/{id}", s.requireMember(http.HandlerFunc(s.getPlace)))
	mux.Handle("POST /place/{id}", s.requireMember(http.HandlerFunc(s.postPlace)))
	mux.Handle("GET /duel", s.requireMember(http.HandlerFunc(s.getDuel)))
	mux.Handle("POST /duel", s.requireMember(http.HandlerFunc(s.postDuel)))

	mux.Handle("GET /me", s.requireMember(http.HandlerFunc(s.getMe)))
	mux.Handle("GET /ours", s.requireMember(http.HandlerFunc(s.getOurs)))
	mux.Handle("GET /taste", s.requireMember(http.HandlerFunc(s.getTaste)))
	mux.Handle("GET /round", s.requireMember(http.HandlerFunc(s.getRound)))
	mux.Handle("POST /round", s.requireMember(http.HandlerFunc(s.postRound)))
	mux.Handle("GET /account", s.requireMember(http.HandlerFunc(s.getAccount)))
	mux.Handle("POST /account/leave", s.requireMember(http.HandlerFunc(s.postLeave)))

	s.mux = mux
}

// requireMember resolves the session cookie to a real member.
//
// It checks that the member still exists rather than trusting the id in the
// cookie, because a re-seeded database reassigns ids and the alternative to
// this check is rendering somebody else's shelf.
func (s *Server) requireMember(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := s.auth.Session(r)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if _, err := s.store.Member(r.Context(), id); err != nil {
			s.auth.ClearSession(w)
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func cacheStatic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Covers never change once fetched and are the heavy part of the shelf;
		// the versioned query string on css and js handles their busting.
		//
		// The prefix is the FULL request path: this wraps the outside of
		// http.StripPrefix, so the path here is still "/static/covers/001.jpg".
		// Matching on "/covers/" silently matched nothing and every cover was
		// served with the five-minute default.
		if strings.HasPrefix(r.URL.Path, "/static/covers/") {
			w.Header().Set("Cache-Control", "public, max-age=2592000, immutable")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=300")
		}
		next.ServeHTTP(w, r)
	})
}

// ------------------------------------------------------------------- views ---

// One flat view struct for every page, with its fields grouped by screen.
//
// Not per-page view types and not map[string]any: a single struct means a
// template can be rendered against a zero value in a test, which is what the
// "every page survives an empty database" test depends on.
type view struct {
	Ver    string
	Me     *Member
	Nav    string
	Error  string
	Notice string
	Name   string // echoed back into a rejected login or sign-up form

	Members []Member

	// The books the viewer has open, on every page that offers the strip.
	// Shared rather than per-page: the shelf and My list are the two places the
	// header lands on, and the point is that it is in both.
	ReadingNow []readingNow

	// Shelf
	Query       string // the shelf search box
	Showing     int    // tiles after filtering, when Query is set
	Tiles       []shelfTile
	Reading     int
	Finished    int
	Abandoned   int
	Unread      int
	ToPlace     int
	NextToPlace int64

	// One book
	Book          *Book
	HasCover      bool
	Entry         ShelfEntry
	HasEntry      bool
	MyPage        int
	MyPct         float64
	MyBarClass    string
	MyPosition    int
	Margins       []marginView
	HiddenMargins int
	MyVerdict     string
	// IPercent means the viewer reads THIS book without page numbers, so every
	// position on the page is printed as "47%" rather than "p.47".
	IPercent bool
	// IChapters means the viewer is listening to THIS book, so positions print
	// as "chapter 12 of 61". Every number in and out of the form is a chapter
	// number; the store converts. MyPage is already the number to show.
	IChapters bool
	Unlocked  bool
	// IReadIt gates the verdicts separately from Unlocked. A book the club has
	// already discussed stays open forever, but somebody who joined afterwards
	// must still read it before they are shown what everyone said.
	IReadIt     bool
	Verdicts    []verdictView
	DoneCount   int
	MemberCount int

	// Duels
	DuelKind   string // "place" or "refine"
	Subject    *Book  // the book being placed; nil when refining
	Left       *Book
	Right      *Book
	LeftCover  bool
	RightCover bool
	Asked      int
	Total      int
	Preload    string // the next pair's cover URLs, space separated

	// My list
	Rows []rankRow

	// Ours
	Club       []ClubEntry
	ClubSingle []ClubEntry
	Risers     []ClubEntry
	Fallers    []ClubEntry

	// Taste
	Mine       []Agreement
	Agreements []Agreement
	Divisive   []ClubEntry
	Unanimous  []ClubEntry

	// Round
	Status     *RoundStatus
	Chart      *Chart
	DaysLate   int
	Projection Projection
	Catalogue  []Book
}

type shelfTile struct {
	Book     Book
	Hidden   bool // filtered out by the search; rendered, but not shown
	HasCover bool
	State    string
	Position int // my placement, 0 when unranked
	Pct      float64
	BarClass string
	Unlocked bool
}

// StateClass pairs with the .s-* block in app.css. A state with no class there
// renders as an unmarked tile.
func (t shelfTile) StateClass() string {
	if t.State == "" {
		return "s-unread"
	}
	return "s-" + t.State
}

// readingNow is one book the viewer currently has open, for the "Reading now"
// strip at the top of the shelf and of My list.
//
// It exists because the only routes to the book you are actually reading were
// the round page and a search through a hundred tiles. Both pages that carry
// the strip already load the viewer's shelf, so it costs one LatestPage per
// open book — in practice one.
type readingNow struct {
	Book     Book
	HasCover bool
	Pct      float64
	BarClass string
	Page     int
	Pages    int
	Percent  bool // counted on a screen, so the position prints as a percentage
	Chapters bool // listened to, so the position prints as a chapter number
}

type marginView struct {
	Note   Note
	Author *Member
	AtPage int // the anchor translated into the reader's own edition
	Mine   bool
}

type verdictView struct {
	Note   Note
	Author *Member
	Mine   bool
}

type rankRow struct {
	Position int
	Book     Book
	HasCover bool
}

// coverRef is what the "cover" partial renders.
//
// Whether a cover file exists is known only to the server (findCovers, at
// boot), and a template cannot find out on its own: the obvious trick, an
// onerror attribute falling back to a typographic tile, is an inline event
// handler and this CSP blocks those. So the decision is made here and travels
// into the partial.
type coverRef struct {
	Book Book
	Has  bool
	Size string // lg, md or sm — picks a CSS class, not a pixel count
}

// ---------------------------------------------------------------- handlers ---

func (s *Server) getLogin(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth.Session(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	// Deliberately no list of members to pick from. A dropdown of names would
	// be friendlier and would also publish the club's roster to anybody who
	// loads the page.
	s.render(w, r, "login.html", view{Nav: "login"})
}

func (s *Server) postLogin(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")

	member, err := s.store.MemberByName(r.Context(), name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.auth.Login(member, r.FormValue("password")); err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		s.render(w, r, "login.html", view{Nav: "login", Error: err.Error(), Name: name})
		return
	}

	s.auth.SetSession(w, member.ID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) getSignup(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth.Session(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.render(w, r, "signup.html", view{Nav: "login"})
}

// postSignup creates an account, gated by the club's invite code.
//
// The code is checked FIRST, before the name is even looked at. Checking
// availability first would turn this page into a way to ask "is there a member
// called X?" without knowing the code at all.
func (s *Server) postSignup(w http.ResponseWriter, r *http.Request) {
	var (
		name     = r.FormValue("name")
		password = r.FormValue("password")
	)
	reject := func(err error) {
		w.WriteHeader(http.StatusUnauthorized)
		s.render(w, r, "signup.html", view{Nav: "login", Error: err.Error(), Name: name})
	}

	if err := s.auth.CheckInvite(r.FormValue("invite")); err != nil {
		reject(err)
		return
	}
	if err := CheckPasswordStrength(password); err != nil {
		reject(err)
		return
	}
	hash, err := HashPassword(password)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	member, err := s.store.CreateMember(r.Context(), name, hash)
	if err != nil {
		if errors.Is(err, ErrNameTaken) || errors.Is(err, ErrInvalidMember) {
			reject(err)
			return
		}
		s.fail(w, r, err)
		return
	}

	s.log.Info("member joined", "member", member.Name, "id", member.ID)
	s.auth.SetSession(w, member.ID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) getAccount(w http.ResponseWriter, r *http.Request) {
	members, err := s.store.Members(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, "account.html", view{
		Me: s.me(r), Nav: "account", Members: members, MemberCount: len(members),
	})
}

// postLeave deactivates the signed-in member's own account.
//
// This is the only way out, and it exists because of the vault rather than for
// tidiness: a book opens when every member is done with it, so an account
// nobody uses — a duplicate, a typo, somebody who drifted away — would block
// every discussion the club ever has again. Leaving also releases any book the
// member was the last holdout on; see Store.Deactivate.
//
// Nothing they wrote is deleted. Their verdicts and notes stay where they are.
func (s *Server) postLeave(w http.ResponseWriter, r *http.Request) {
	me := s.me(r)
	if me == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	// Typing the name is the confirmation. There is no undo from inside the
	// app: a deactivated account cannot log back in.
	if !strings.EqualFold(strings.TrimSpace(r.FormValue("confirm")), me.Name) {
		members, err := s.store.Members(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		s.render(w, r, "account.html", view{
			Me: me, Nav: "account", Members: members, MemberCount: len(members),
			Error: "Type your name exactly to confirm.",
		})
		return
	}
	if err := s.store.Deactivate(r.Context(), me.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	s.log.Info("member left", "member", me.Name, "id", me.ID)
	s.auth.ClearSession(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) postLogout(w http.ResponseWriter, r *http.Request) {
	s.auth.ClearSession(w)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) getShelf(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)

	books, err := s.store.Books(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	mine, err := s.store.Shelf(ctx, me.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	order, err := s.store.Ranking(ctx, me.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	all, err := s.store.AllShelf(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	memberCount, err := s.store.MemberCount(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	unlocked := unlockedSet(all, memberCount)

	position := map[int64]int{}
	for i, id := range order {
		position[id] = i + 1
	}

	// The search runs on the server so the page works with JavaScript off and so
	// a filtered shelf is a shareable URL. app.js then filters the same tiles
	// live, which is the same answer without the round trip.
	v := view{Me: me, Nav: "shelf", MemberCount: memberCount, Query: r.URL.Query().Get("q")}
	terms := searchTerms(v.Query)

	for _, b := range books {
		// The counts below are of the WHOLE shelf, not the filtered view: "12
		// finished" changing because you typed a search would be nonsense.
		matches := matchesQuery(b, terms)
		if matches {
			v.Showing++
		}
		tile := shelfTile{
			Hidden:   !matches,
			Book:     b,
			HasCover: s.covers[b.ID],
			Position: position[b.ID],
			Unlocked: unlocked[b.ID],
		}
		if e, ok := mine[b.ID]; ok {
			tile.State = e.State
			switch e.State {
			case StateFinished:
				tile.Pct = 100
				v.Finished++
			case StateAbandoned:
				v.Abandoned++
			default:
				page, err := s.store.LatestPage(ctx, me.ID, b.ID)
				if err != nil {
					s.fail(w, r, err)
					return
				}
				tile.Pct = pctOf(page, e.Pages(b.Pages))
				v.Reading++
			}
		} else {
			v.Unread++
		}
		tile.BarClass = barClass(tile.Pct)
		v.Tiles = append(v.Tiles, tile)
	}

	v.ReadingNow, err = s.readingNowFor(ctx, me.ID, mine, booksByID(books))
	if err != nil {
		s.fail(w, r, err)
		return
	}

	unplaced := Unplaced(mine, order)
	v.ToPlace = len(unplaced)
	if len(unplaced) > 0 {
		v.NextToPlace = unplaced[0]
	}
	s.render(w, r, "shelf.html", v)
}

// matchesQuery is the shelf search: every word has to appear somewhere in the
// title or the author, case-insensitively.
//
// Requiring every word rather than any is what makes two words useful — "austen
// pers" narrows to Persuasion, where either word alone would not. Deliberately
// substring rather than prefix: people remember "mockingbird", not "To Kill a".
func matchesQuery(b Book, terms []string) bool {
	hay := strings.ToLower(b.Title + " " + b.Author)
	for _, t := range terms {
		if !strings.Contains(hay, t) {
			return false
		}
	}
	return true
}

func searchTerms(q string) []string {
	return strings.Fields(strings.ToLower(strings.TrimSpace(q)))
}

func (s *Server) getBook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)

	book, err := s.store.Book(ctx, atoi64(r.PathValue("id")))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	members, err := s.store.Members(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	byID := membersByID(members)

	entry, hasEntry, err := s.store.ShelfFor(ctx, me.ID, book.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page, err := s.store.LatestPage(ctx, me.ID, book.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	myPages := entry.Pages(book.Pages)
	myPct := pctOf(page, myPages)
	if entry.State == StateFinished {
		myPct = 100
	}

	v := view{
		Me:          me,
		Nav:         "shelf",
		Members:     members,
		Book:        book,
		HasCover:    s.covers[book.ID],
		Entry:       entry,
		HasEntry:    hasEntry,
		MyPage:      entry.Reported(page),
		MyPct:       myPct,
		MyBarClass:  barClass(myPct),
		MemberCount: len(members),
	}

	// Marginalia the reader has earned. Their own are always included; the
	// store does the gating.
	margins, err := s.store.Margins(ctx, book.ID, me.ID, myPct)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for _, n := range margins {
		v.Margins = append(v.Margins, marginView{
			Note:   n,
			Author: byID[n.MemberID],
			// Shown in the reader's own pages, not the author's: an anchor is a
			// fraction of the way through precisely so it can be retranslated —
			// into their chapter numbers if that is what they have.
			AtPage: entry.Reported(int(math.Round(n.AnchorPct / 100 * float64(myPages)))),
			Mine:   n.MemberID == me.ID,
		})
	}
	if v.HiddenMargins, err = s.store.HiddenMargins(ctx, book.ID, me.ID, myPct); err != nil {
		s.fail(w, r, err)
		return
	}

	if mine, ok, err := s.store.MyVerdict(ctx, me.ID, book.ID); err != nil {
		s.fail(w, r, err)
		return
	} else if ok {
		v.MyVerdict = mine.Body
	}

	// Verdicts is self-gating: it returns nothing at all while the book is
	// sealed, so this is not a place a missing guard could leak one.
	verdicts, err := s.store.Verdicts(ctx, book.ID, me.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for _, n := range verdicts {
		v.Verdicts = append(v.Verdicts, verdictView{
			Note:   n,
			Author: byID[n.MemberID],
			Mine:   n.MemberID == me.ID,
		})
	}
	if v.Unlocked, err = s.store.Unlocked(ctx, book.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	v.IReadIt = hasEntry && entry.Done()
	v.IPercent = entry.TracksPercent()
	v.IChapters = entry.TracksChapters()

	all, err := s.store.AllShelf(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for _, e := range all {
		if e.BookID == book.ID && e.Done() {
			v.DoneCount++
		}
	}

	order, err := s.store.Ranking(ctx, me.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if i := indexOf(order, book.ID); i >= 0 {
		v.MyPosition = i + 1
	}

	s.render(w, r, "book.html", v)
}

func (s *Server) postState(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)
	bookID := atoi64(r.PathValue("id"))

	state := r.FormValue("state")
	unit := r.FormValue("unit")

	// Each unit asks for its own scale under its own field name, because "how
	// many pages is your copy?" is the wrong question for two of the three and
	// a form cannot relabel one box three ways. The groups the member did not
	// choose are hidden by the stylesheet, which does not stop them submitting,
	// so the unit decides which answer to read rather than whichever arrived.
	//
	// Percent names no field at all: SetState pins its scale at 100.
	pages := int(atoi64(r.FormValue("edition_pages")))
	if unit == UnitChapters {
		pages = int(atoi64(r.FormValue("chapter_count")))
	}

	if err := s.store.SetState(ctx, me.ID, bookID, state, unit, pages); err != nil {
		s.failValidation(w, r, err)
		return
	}

	// Finishing leads straight into placing the book. The ranking only ever
	// gets built because this is the path of least resistance at the exact
	// moment somebody has an opinion.
	if state == StateFinished {
		http.Redirect(w, r, fmt.Sprintf("/place/%d", bookID), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/books/%d", bookID), http.StatusSeeOther)
}

func (s *Server) postProgress(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)
	bookID := atoi64(r.PathValue("id"))

	if err := s.store.LogProgress(ctx, me.ID, bookID, int(atoi64(r.FormValue("page")))); err != nil {
		s.failValidation(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/books/%d", bookID), http.StatusSeeOther)
}

func (s *Server) postNote(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)
	bookID := atoi64(r.PathValue("id"))

	switch r.FormValue("kind") {
	case KindVerdict:
		if err := s.store.SaveVerdict(ctx, me.ID, bookID, r.FormValue("body")); err != nil {
			s.failValidation(w, r, err)
			return
		}
	case KindMargin:
		book, err := s.store.Book(ctx, bookID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		entry, _, err := s.store.ShelfFor(ctx, me.ID, bookID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		// The anchor is stored as a fraction of this member's own edition, so
		// it can be retranslated into anybody else's page numbers.
		at := entry.Position(int(atoi64(r.FormValue("page"))))
		if err := s.store.AddMargin(ctx, me.ID, bookID, pctOf(at, entry.Pages(book.Pages)), r.FormValue("body")); err != nil {
			s.failValidation(w, r, err)
			return
		}
	default:
		s.failValidation(w, r, fmt.Errorf("%w: unknown kind", ErrInvalidNote))
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/books/%d", bookID), http.StatusSeeOther)
}

// getPlace shows the next comparison needed to place a finished book.
//
// It also commits the placement when the bracket has closed. That makes this
// GET a mutation, which is deliberate and safe: the write is idempotent —
// saving the same computed order twice produces the same list — and it is what
// lets somebody abandon the duel halfway, come back a week later, and resume
// from the votes they already cast rather than starting over.
func (s *Server) getPlace(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)
	bookID := atoi64(r.PathValue("id"))

	book, err := s.store.Book(ctx, bookID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ins, order, err := s.plan(ctx, me.ID, bookID)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	// Already in the list — somebody revisited the URL, or two tabs raced.
	// Moving on is right; inserting again would duplicate it.
	if ins.AlreadyPlaced {
		s.redirectAfterPlacing(w, r, me.ID)
		return
	}

	if ins.Done() {
		if err := s.store.SaveRanking(ctx, me.ID, InsertAt(order, bookID, ins.Position)); err != nil {
			s.fail(w, r, err)
			return
		}
		s.redirectAfterPlacing(w, r, me.ID)
		return
	}

	opponent, err := s.store.Book(ctx, ins.Opponent)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, "duel.html", view{
		Me:         me,
		Nav:        "place",
		DuelKind:   "place",
		Subject:    book,
		Left:       book,
		Right:      opponent,
		LeftCover:  s.covers[book.ID],
		RightCover: s.covers[opponent.ID],
		Asked:      ins.Asked,
		Total:      ins.Total,
		Preload:    s.preloadFor(order, ins),
	})
}

func (s *Server) postPlace(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)
	bookID := atoi64(r.PathValue("id"))

	winner := atoi64(r.FormValue("winner"))
	loser := atoi64(r.FormValue("loser"))

	// Trust the bracket, not the form. A stale or forged pair would otherwise
	// write a vote between two books this insertion never asked about, which
	// would then be replayed into an unrelated placement.
	ins, _, err := s.plan(ctx, me.ID, bookID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !validPair(ins, bookID, winner, loser) {
		http.Redirect(w, r, fmt.Sprintf("/place/%d", bookID), http.StatusSeeOther)
		return
	}
	if err := s.store.AddVote(ctx, me.ID, winner, loser); err != nil {
		s.failValidation(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/place/%d", bookID), http.StatusSeeOther)
}

// validPair accepts only the two books the open bracket is actually asking
// about, in either order.
func validPair(ins Insertion, bookID, winner, loser int64) bool {
	if ins.Done() || winner == loser || winner <= 0 || loser <= 0 {
		return false
	}
	want := map[int64]bool{bookID: true, ins.Opponent: true}
	return want[winner] && want[loser]
}

func (s *Server) plan(ctx context.Context, memberID, bookID int64) (Insertion, []int64, error) {
	order, err := s.store.Ranking(ctx, memberID)
	if err != nil {
		return Insertion{}, nil, err
	}
	votes, err := s.store.Votes(ctx, memberID)
	if err != nil {
		return Insertion{}, nil, err
	}
	return PlanInsertion(order, bookID, latestWinners(votes)), order, nil
}

// redirectAfterPlacing moves straight to the next unplaced book, so a backlog
// of three finished books is three uninterrupted runs of taps rather than three
// trips through the shelf.
func (s *Server) redirectAfterPlacing(w http.ResponseWriter, r *http.Request, memberID int64) {
	ctx := r.Context()
	mine, err := s.store.Shelf(ctx, memberID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	order, err := s.store.Ranking(ctx, memberID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if next := Unplaced(mine, order); len(next) > 0 {
		http.Redirect(w, r, fmt.Sprintf("/place/%d", next[0]), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/me", http.StatusSeeOther)
}

// preloadFor names the covers the next comparison will need, whichever way this
// one is answered. Two images either way, fetched while the reader is looking
// at the current pair — which is the whole reason the duel loop feels instant
// without any client-side navigation.
func (s *Server) preloadFor(order []int64, ins Insertion) string {
	var urls []string
	for _, next := range ins.nextOpponents(order) {
		if s.covers[next] {
			urls = append(urls, fmt.Sprintf("/static/covers/%03d.jpg", next))
		}
	}
	return strings.Join(urls, " ")
}

func (s *Server) getDuel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)

	order, err := s.store.Ranking(ctx, me.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	votes, err := s.store.Votes(ctx, me.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	a, b, ok := PickRefinement(order, latestWinners(votes), rand.New(rand.NewSource(time.Now().UnixNano())))
	if !ok {
		s.render(w, r, "duel.html", view{Me: me, Nav: "duel", DuelKind: "refine",
			Notice: "Rank at least two books and there will be something to argue about."})
		return
	}
	left, err := s.store.Book(ctx, a)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	right, err := s.store.Book(ctx, b)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, "duel.html", view{
		Me: me, Nav: "duel", DuelKind: "refine",
		Left: left, Right: right,
		LeftCover: s.covers[a], RightCover: s.covers[b],
	})
}

func (s *Server) postDuel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)

	winner := atoi64(r.FormValue("winner"))
	loser := atoi64(r.FormValue("loser"))

	order, err := s.store.Ranking(ctx, me.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// Both must already be ranked. A refinement is an edit to an existing list,
	// never a way to sneak an unfinished book into it.
	if indexOf(order, winner) < 0 || indexOf(order, loser) < 0 {
		http.Redirect(w, r, "/duel", http.StatusSeeOther)
		return
	}
	if err := s.store.AddVote(ctx, me.ID, winner, loser); err != nil {
		s.failValidation(w, r, err)
		return
	}
	if next, moved := Lift(order, winner, loser); moved {
		if err := s.store.SaveRanking(ctx, me.ID, next); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	http.Redirect(w, r, "/duel", http.StatusSeeOther)
}

func (s *Server) getMe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)

	order, err := s.store.Ranking(ctx, me.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	books, err := s.store.Books(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	byID := booksByID(books)

	v := view{Me: me, Nav: "me"}
	for i, id := range order {
		if b, ok := byID[id]; ok {
			v.Rows = append(v.Rows, rankRow{Position: i + 1, Book: b, HasCover: s.covers[id]})
		}
	}
	mine, err := s.store.Shelf(ctx, me.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v.ReadingNow, err = s.readingNowFor(ctx, me.ID, mine, byID)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	unplaced := Unplaced(mine, order)
	v.ToPlace = len(unplaced)
	if len(unplaced) > 0 {
		v.NextToPlace = unplaced[0]
	}
	s.render(w, r, "me.html", v)
}

// readingNowFor collects the viewer's open books, furthest along first.
//
// The order is set explicitly because `mine` is a map: ranging over it straight
// into the view would reshuffle the strip on every reload for anybody reading
// two books at once.
func (s *Server) readingNowFor(ctx context.Context, memberID int64, mine map[int64]ShelfEntry, byID map[int64]Book) ([]readingNow, error) {
	var out []readingNow
	for id, e := range mine {
		if e.State != StateReading {
			continue
		}
		b, ok := byID[id]
		if !ok {
			continue
		}
		page, err := s.store.LatestPage(ctx, memberID, id)
		if err != nil {
			return nil, err
		}
		pages := e.Pages(b.Pages)
		pct := pctOf(page, pages)
		out = append(out, readingNow{
			Book:     b,
			HasCover: s.covers[id],
			Pct:      pct,
			BarClass: barClass(pct),
			Page:     e.Reported(page),
			Pages:    pages,
			Percent:  e.TracksPercent(),
			Chapters: e.TracksChapters(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pct != out[j].Pct {
			return out[i].Pct > out[j].Pct
		}
		return out[i].Book.ID < out[j].Book.ID
	})
	return out, nil
}

func (s *Server) getOurs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	books, err := s.store.Books(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rankings, err := s.store.AllRankings(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	members, err := s.store.Members(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	agreed, single := BuildClub(books, rankings)
	s.render(w, r, "ours.html", view{
		Me: s.me(r), Nav: "ours", Members: members,
		Club: agreed, ClubSingle: single,
		Risers:  Risers(agreed, 8),
		Fallers: Fallers(agreed, 8),
	})
}

func (s *Server) getTaste(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)

	books, err := s.store.Books(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rankings, err := s.store.AllRankings(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	members, err := s.store.Members(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	agreed, _ := BuildClub(books, rankings)
	all := Agreements(members, rankings)
	s.render(w, r, "taste.html", view{
		Me: me, Nav: "taste", Members: members,
		Mine: Involving(all, me.ID), Agreements: all,
		Divisive:  Divisive(agreed, 6),
		Unanimous: Unanimous(agreed, 6),
	})
}

func (s *Server) getRound(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := s.me(r)
	now := time.Now()

	books, err := s.store.Books(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	members, err := s.store.Members(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	all, err := s.store.AllShelf(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	latched, err := s.store.LatchedOpen(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	v := view{
		Me: me, Nav: "round", Members: members, Catalogue: books,
		MemberCount: len(members),
		Projection:  Project(books, all, latched, len(members), now),
	}

	round, ok, err := s.store.CurrentRound(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if ok {
		book, err := s.store.Book(ctx, round.BookID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		readings, err := s.store.ProgressFor(ctx, round.BookID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		series := BuildPace(members, *book, all, readings, now)

		status := &RoundStatus{Round: round, Book: *book, Target: round.TargetOn, Series: series, Total: len(members)}
		for _, e := range all {
			if e.BookID == book.ID && e.Done() {
				status.DoneCount++
			}
		}
		v.Status = status
		v.Chart = NewPaceChart(*book, series, round.TargetOn, now, s.loc)
		v.DaysLate = status.DaysLate(now)
	}
	s.render(w, r, "round.html", v)
}

func (s *Server) postRound(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if id := atoi64(r.FormValue("close")); id > 0 {
		// Already closed is not a failure — two people tapping "done" is the
		// expected way this happens.
		if err := s.store.CloseRound(ctx, id); err != nil && !errors.Is(err, sql.ErrNoRows) {
			s.fail(w, r, err)
			return
		}
		http.Redirect(w, r, "/round", http.StatusSeeOther)
		return
	}
	if err := s.store.OpenRound(ctx, atoi64(r.FormValue("book_id")), r.FormValue("target_on")); err != nil {
		s.failValidation(w, r, err)
		return
	}
	http.Redirect(w, r, "/round", http.StatusSeeOther)
}

// ----------------------------------------------------------------- plumbing ---

func (s *Server) me(r *http.Request) *Member {
	id, ok := s.auth.Session(r)
	if !ok {
		return nil
	}
	m, err := s.store.Member(r.Context(), id)
	if err != nil {
		return nil
	}
	return m
}

func (s *Server) parseTemplates() error {
	pages, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		return err
	}
	funcs := template.FuncMap{
		"day":   func(t time.Time) string { return t.In(s.loc).Format("2 Jan 2006") },
		"short": func(t time.Time) string { return t.In(s.loc).Format("2 Jan") },
		"pct":   func(f float64) string { return strconv.FormatFloat(f, 'f', 0, 64) },
		"pct1":  func(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) },
		"bar":   barClass,
		"ratio": func(n, of int) float64 {
			if of <= 0 {
				return 0
			}
			return float64(n) / float64(of) * 100
		},
		"cover": func(id int64) string { return fmt.Sprintf("/static/covers/%03d.jpg", id) },
		// Templates cannot build a struct, so the "cover" partial's argument is
		// assembled here instead.
		"cov": func(b Book, has bool, size string) coverRef {
			return coverRef{Book: b, Has: has, Size: size}
		},
		// Whether a cover exists is a property of the deployment, not of any
		// row, so pages that render a Book without a surrounding view type ask
		// for it directly instead of threading a bool through every struct.
		"hascover": func(id int64) bool { return s.covers[id] },
		// Templates cannot build a slice, so the help partial's paragraphs are
		// collected here.
		"para": func(parts ...string) []string { return parts },
		"add":  func(a, b int) int { return a + b },
		"abs": func(n int) int {
			if n < 0 {
				return -n
			}
			return n
		},
		"signed": func(n int) string {
			if n > 0 {
				return "+" + strconv.Itoa(n)
			}
			return strconv.Itoa(n)
		},
		"place": func(n int) string {
			// 1st, 2nd, 3rd, 4th — including the 11th/12th/13th exceptions.
			suffix := "th"
			if n%100 < 11 || n%100 > 13 {
				switch n % 10 {
				case 1:
					suffix = "st"
				case 2:
					suffix = "nd"
				case 3:
					suffix = "rd"
				}
			}
			return strconv.Itoa(n) + suffix
		},
	}

	s.tmpl = make(map[string]*template.Template)
	for _, page := range pages {
		name := strings.TrimPrefix(page, "templates/")
		if name == "layout.html" {
			continue
		}
		// Each page is parsed together with the layout into its own set, so
		// every page may define "content" without colliding with the others.
		t, err := template.New("layout.html").Funcs(funcs).
			ParseFS(templateFS, "templates/layout.html", page)
		if err != nil {
			return fmt.Errorf("parse %s: %w", name, err)
		}
		s.tmpl[name] = t
	}
	if len(s.tmpl) == 0 {
		return errors.New("no templates found")
	}
	return nil
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, page string, v view) {
	t, ok := s.tmpl[page]
	if !ok {
		s.fail(w, r, errors.New("no such template: "+page))
		return
	}
	// Set centrally so no handler has to remember the cache-busting version.
	v.Ver = s.assetVer
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.Execute(w, v); err != nil {
		// Too late for a status code: the response has already started.
		s.log.Error("render", "page", page, "err", err)
	}
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Error("request", "method", r.Method, "path", r.URL.Path, "err", err)
	http.Error(w, "something broke", http.StatusInternalServerError)
}

// failValidation answers 422 for input that is permanently wrong, so a client
// can tell "never going to work" from "try again later".
func (s *Server) failValidation(w http.ResponseWriter, r *http.Request, err error) {
	for _, sentinel := range []error{ErrInvalidState, ErrInvalidProgress, ErrInvalidNote, ErrInvalidRound, ErrInvalidRanking} {
		if errors.Is(err, sentinel) {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
	}
	s.fail(w, r, err)
}

// assetVersion fingerprints the stylesheet and script so a deploy busts their
// caches without touching any template.
func assetVersion(fsys fs.FS) string {
	h := sha256.New()
	for _, name := range []string{"static/app.css", "static/app.js"} {
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			continue
		}
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:8]
}

// findCovers records which books have a cover image, once, at boot. Doing it
// per request would stat a hundred files to draw the shelf.
func findCovers(fsys fs.FS) map[int64]bool {
	out := map[int64]bool{}
	entries, err := fs.ReadDir(fsys, "static/covers")
	if err != nil {
		return out
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".jpg") {
			continue
		}
		if id := atoi64(strings.TrimSuffix(name, ".jpg")); id > 0 {
			out[id] = true
		}
	}
	return out
}

func membersByID(members []Member) map[int64]*Member {
	out := make(map[int64]*Member, len(members))
	for i := range members {
		out[members[i].ID] = &members[i]
	}
	return out
}

func booksByID(books []Book) map[int64]Book {
	out := make(map[int64]Book, len(books))
	for _, b := range books {
		out[b.ID] = b
	}
	return out
}

// unlockedSet is the vault gate for a whole page of books at once, computed
// from rows already loaded rather than a query per book.
func unlockedSet(all []ShelfEntry, memberCount int) map[int64]bool {
	done := map[int64]int{}
	for _, e := range all {
		if e.Done() {
			done[e.BookID]++
		}
	}
	out := map[int64]bool{}
	if memberCount <= 0 {
		return out
	}
	for bookID, n := range done {
		if n >= memberCount {
			out[bookID] = true
		}
	}
	return out
}
