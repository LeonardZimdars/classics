# classics

A book club working through Penguin's hundred must-read classics, as voted by
Penguin's readers. Six people, no schedule, one rule: nobody talks about a book
until everybody has finished it.

The app does three things. It lets each member build a personal ranking of the
hundred by pairwise comparison. It aggregates those into the club's own canon and
sets that against Penguin's order. And it holds everybody's writing about a book
until the last person is done, so nothing here can spoil a book for somebody who
is behind.

`CLAUDE.md` is a symlink to this file. Two names, one file, no drift.

## The requirement that outranks everything else

**Nothing in this app may reveal any part of a book to somebody who has not read
that far.** Not a note, not a verdict, not a count, not an aggregate.

Everything else is negotiable. That is not. It is the reason the app exists
rather than a group chat, and it is why two features are built the way they are:

- A **verdict** is sealed until every member has finished or abandoned the book.
- A **marginal note** is anchored at a position in the text and appears to each
  reader only once they pass it.

Two tests defend this, and they are the most important code in the repository:
`TestVaultStaysSealedUntilEverybodyIsDone` and
`TestMarginaliaAppearOnlyOncePassed`, plus their end-to-end counterparts
`TestSealedVerdictsNeverReachTheBrowser` and
`TestMarginaliaArriveInTheReadersOwnPageNumbers`. If one of them fails, the app
has leaked somebody's private writing. Do not "fix" such a failure by changing
the test.

The seal is enforced **inside the SQL**, not by a check the caller is trusted to
perform first — see `Store.Verdicts`. There is deliberately no function in this
codebase that can return a sealed verdict.

## Stack

Go standard library, one real dependency for SQLite (`modernc.org/sqlite`, pure
Go) and one for password hashing (`golang.org/x/crypto/argon2`). Server-rendered
`html/template`. SQLite in a single file. No framework, no bundler, no build
step, no Node, no JavaScript framework. One container behind Caddy on the shared
VPS managed by `../infra`.

**Everything is embedded in the binary** — templates, stylesheet, script,
catalogue, cover images. The binary is the whole application; the only thing
beside it at runtime is the database file.

Go is **not installed on the development machine**. Build, vet and test run in a
container, with a *named volume* for the module cache because a macOS bind mount
corrupts the `modernc.org/sqlite` extraction:

```sh
docker run --rm -v "$PWD":/src -w /src -v classics-gocache:/cache \
  -e GOPATH=/cache/go -e GOCACHE=/cache/build -e HOME=/tmp \
  --user "$(id -u):$(id -g)" golang:1.25 \
  sh -c 'gofmt -w . && go vet ./... && go test ./...'
```

First use needs the cache volume to exist and be writable:

```sh
docker run --rm -v classics-gocache:/cache golang:1.25 \
  sh -c "mkdir -p /cache/go /cache/build && chown -R $(id -u):$(id -g) /cache"
```

## Layout

| File | Its job |
|---|---|
| `main.go` | Environment into config, open the store, serve, shut down gracefully |
| `server.go` | Routes, middleware, the view struct, the render helpers, template funcs |
| `store.go` | **Every** SQL statement in the application |
| `auth.go` | Sign-up invite code, per-member passwords (argon2id), the signed session cookie |
| `schema.sql` | The whole database, embedded, applied idempotently at every boot. New columns also need `addedColumns` in `store.go` |
| `books.go` | Parses and validates the embedded catalogue |
| `books.json` | The hundred. `id` is the book's stable identity, `rank` is Penguin's reader-voted position, and they are **not** the same number |
| `rank.go` | Binary insertion, the refinement move, the club aggregate |
| `taste.go` | Spearman agreement, divisiveness, the comparison with Penguin |
| `pace.go` | Progress series and the finish-the-hundred projection |
| `chart.go` | SVG geometry. Numbers only — never a colour |
| `templates/` | `layout.html` plus one file per page; shared partials live in the layout. `signup.html` and `account.html` are the only pages outside the reading flow |
| `static/app.css` | The entire design system, hand-written |
| `static/app.js` | Four jobs: preload the next duel, arrow keys, narrow a long list, rescue drafts. All of it progressive enhancement |
| `static/covers/` | `001.jpg`–`100.jpg`, committed. Missing ones are fine |
| `static/icon.svg` | The app mark, and the master every icon PNG beside it is rasterized from. `static/README.md` has the command |
| `static/site.webmanifest` | What makes *Add to Home Screen* launch standalone rather than in a browser tab |
| `tools/fetchmeta/` | One-off: fetch covers from Open Library. Never run in production |

## The catalogue: `id` is not `rank`

They were the same number for the first three weeks of this app's life, and
that was a bug waiting to be found.

The catalogue had been curated against a secondary source rather than Penguin's
own page. Checked against [the published
list](https://www.penguin.co.uk/discover/articles/100-must-read-classic-books),
86 of the hundred titles were right but **57 of their ranks were wrong** — some
wildly, Huckleberry Finn at 31 against a real 73 — and **14 of the books were
not on the list at all**, Zen and the Art of Motorcycle Maintenance among them.
The top was scrambled too: Penguin's number one is *Pride and Prejudice*, not
*The Great Gatsby*.

That matters because `rank` is the entire baseline for the ours-versus-Penguin
comparison — `/ours`, the risers and fallers, the delta column. The club's own
ranking was never affected: that is built from their own duels and references
books by id.

**The correction keeps every id exactly where it was.** A book's id is what
every shelf row, reading, note, placement and vote references, and what its
cover file is named after. Renumbering ids to match the corrected ranks would
have silently repointed all of it at different books, and would have invalidated
roughly 86 cover files instead of 14. So `books.json` now carries an explicit
`id` alongside `rank`, and `rank` is free to be whatever Penguin's readers
actually voted.

Three consequences worth knowing:

- **`seedBooks` no longer seeds once.** It used to return the moment the table
  had rows, which meant the embedded catalogue was read exactly once in the life
  of a database and ignored forever after — so a live database would have kept
  the wrong list permanently. It now reconciles by id at every boot, and is a
  no-op against a database that already matches.
- **Rewriting ranks needs every row to move at once.** `rank` is `UNIQUE`, so
  the corrections collide with each other halfway through. `rankParkingOffset`
  parks every existing rank above the range the file uses, inside the same
  transaction, before the new values land.
- **A row whose id has vanished from the file fails the boot.** It cannot be
  reconciled by guessing, because somebody may have written against it.
  `TestABookTheCatalogueNoLongerKnowsIsRefused`.

`TestTheCatalogueIsCorrectedOnAnExistingDatabase` is the one that matters: it
seeds a database with the old wrong list, writes a reading against a book,
reopens with the corrected catalogue, and checks the ranks moved while the
reading still points at the same book.

`tools/fetchmeta`'s `-only` flag takes an **id**, not a rank, for the same
reason the filenames do.

## The ranking is stored, and that is the central design decision

The obvious approach is to keep only the comparisons and fit an order to them —
Elo, or Bradley-Terry. Both were tried on paper and rejected, **not** for
performance.

They make the app feel arbitrary. A reader casts a handful of comparisons per
book, nowhere near enough for a rating system to converge, so a book that has
just beaten your favourite still sits mid-table; and a duel cast deliberately to
swap two books may move neither. The member ends up arguing with a model instead
of writing a list.

So the ranked list **is** the artifact, in the `rankings` table, and `votes` is
its audit log.

- **Binary insertion.** Finishing a book leads straight into placing it:
  ceil(log2(n+1)) comparisons against the midpoints of the existing list. Six
  taps place the sixtieth book, seven place the hundredth.
- **The state is the votes.** `PlanInsertion` replays the comparisons already
  cast against the current list and returns either the next question or the
  settled position. Nothing is held in a session, so the duel loop survives a
  reload, a bail-out, and a resume a week later. This is why `GET /place/{id}`
  is allowed to commit a placement: the write is idempotent, and statelessness
  is worth more than purity here.
- **Refinement moves exactly one book.** `Lift` puts the winner immediately
  above the loser. Every pair not involving the winner keeps its relative order.
- **A duel's two books are shown in random order.** Always showing the
  currently-higher book first would both leak the ranking and bias the answer
  towards it, making the list unfalsifiable.

`Insertion.AlreadyPlaced` is a distinct state from `Done` because the two
require opposite things of the caller: a settled insertion must be written with
`InsertAt`, an already-placed one must not be. Conflating them put a book in the
list twice — see `TestAPlacedBookIsNeverAskedAboutItself`.

## Editions disagree, so positions are fractions — and some have no pages at all

Six people read six editions with six different page counts. A page number is
meaningless across them, so:

- `shelf.edition_pages` is each member's own copy's length, captured when they
  start a book and **never cleared by a later write** — finishing a book must
  not throw away the number every note on it was anchored against.
- A marginal note stores `anchor_pct`, computed from the author's edition, and
  is redisplayed in each reader's own pages. A note written at page 120 of 300
  shows to somebody with a 600-page copy as "p.240".
- The reveal compares the reader's own percentage against the anchor, so a note
  can surface a page or two early or late. The UI says "p.240" and the
  surrounding copy says "give or take a page".
- The pace chart is in percent for the same reason. Page numbers would make
  whoever owns the large-print copy look like a prodigy.

**A Kindle or audiobook reader has no page numbers**, and `shelf.unit` is how
they say so. There are three values — `pages`, `percent`, `chapters` — and none
of them is a special case in any calculation: everything already works in
fractions of the way through, so each is simply somebody whose edition is a
particular number of units long. A percent reader's is a hundred (`SetState`
sets `edition_pages = 100`); a listener's is however many chapters their
recording has. Every computation downstream is correct without knowing anything
about it, and the column decides what gets *printed* — "47%", or
"chapter 12 of 61", rather than "p.47".

Switching part-way through a book **rescales the readings already logged**
(`SetState`). Without that, moving from a 300-page paperback to a phone would
reinterpret "page 150" as 150% and clamp every past reading to the end of the
book. Somebody will start a book on paper and finish it on a screen —
`TestSwitchingUnitMidBookRescalesWhatIsAlreadyLogged`, and
`TestSwitchingBetweenChaptersAndPagesRescalesWhatIsLogged` for the listener who
does half a book in the car.

### Chapters are off by one, and that is the whole of them

An audiobook gives its listener chapter numbers and nothing else, so `chapters`
is the one unit whose reported number is **not** a position: reporting chapter
n means "I have finished n-1 and I am now inside n", so it stands for the
boundary *before* n and the stored position runs 0 to N-1.

`ShelfEntry.Position` and `ShelfEntry.Reported` are that subtraction and its
inverse, and they are **the only two places in the application that know**. A
second place that adds or subtracts a one is how somebody's marginal note ends up
a chapter away from where they pinned it, which in this app means arriving early
— so route every number through the pair rather than adjusting it in a handler
or a template. `LogProgress` converts on the way in; `view.MyPage`,
`marginView.AtPage` and `readingNow.Page` are already the numbers to show.

Two consequences worth knowing:

- **Being in the last chapter is not being finished.** Chapter N of N is
  (N-1)/N of the way in, and reaching 100% is what finishing the book says.
  `TestLoggingAChapterMeansTheOneBeforeItIsFinished` pins both ends.
- **`chapters` is the one unit that cannot infer its own scale.** A percent
  reader is out of 100 and a page reader falls back to the catalogue's length,
  but a listener has neither, and inheriting the catalogue's page count would
  render "chapter 12 of 480". So `SetState` *requires* a count with it —
  `TestCountingInChaptersNeedsTheNumberOfChapters` — and the mid-book switch
  form deliberately offers no default for it.

Her chapter count is also the right authority rather than anything derived from
the text: audiobooks merge and split chapters, and the recording she is actually
listening to is the thing her progress should be a fraction of. A chapter-to-
percentage table built from Project Gutenberg was measured against this and
rejected: half the hundred books have no Gutenberg text at all, and for those
that do it moves a chapter boundary by only one to four percentage points
against a translation and an edition that are not hers.

`TestMarginaliaCrossBetweenAListenerAndAPageReader` is the test that matters
most here, because it is the one that fails if the subtraction escapes: a note
pinned in chapter 11 of 20 has to reach a 300-page reader at p.150, and theirs
has to reach her at ch.11.

## Abandoning counts as done

It has to. The vault opens when everybody is done, and without this one person
giving up on *Ulysses* would seal that discussion for the rest of their lives.
`'abandoned'` exists for that reason alone. The same gate decides when a book
counts towards the club projection.

A book you abandoned is **not** ranked. You cannot rank what you did not finish,
and an abandonment is already expressed — loudly — by being an abandonment.

## Identity: everyone signs themselves up, behind an invite code

More machinery than a club of six needs for anything except the vault, which is
the point of the app. A shared password plus a "who are you?" screen would let
any member open any other member's sealed verdict by claiming to be them. That
does not weaken the feature so much as delete it.

So: one account each, chosen by its owner — a name, a password, argon2id, an
HMAC-signed cookie carrying the member id. There is **no seeded roster and no
administrator**.

**`CLASSICS_INVITE` is what keeps sign-up from being open to the internet**, and
the consequence of leaving it off is worse than the usual nuisance: a book's
notes open only when *every* member is done with it, so one stranger who never
reads anything seals every discussion the club ever has again. The code shares
the login throttle, since it is the one secret somebody can stand outside and
guess at. The app refuses to boot without it.

`/signup` checks the invite code **before it looks at the name**. The other
order turns the page into a way to ask "is there a member called X?" without
knowing the code — see `TestSignupChecksTheInviteBeforeTheName`. For the same
reason the login page offers a text field rather than a list of members to pick
from: a dropdown would be friendlier and would publish the roster to anybody who
loaded the page.

Names are `UNIQUE COLLATE NOCASE`. Without that, "Leo" and "leo" are two
accounts that look identical in every list and vote twice in every vault.

The MAC covers a scope string (`"session"`) as well as the payload. Without
that, a token minted for one purpose would verify for another the moment a
second signed cookie is added — the usual way this kind of scheme quietly breaks
later.

The login throttle is **global**, not per IP: six people behind two home
connections cannot be rate-limited per address without locking out the club.

### Leaving, and why it exists

A member can deactivate their own account at `/account`. Nothing else can —
there is no admin — and a deactivated account **cannot sign in again**.

This is not a tidiness feature. The vault opens when every member is done, so a
duplicate account, a typo, or somebody who drifted away would block every
discussion from then on. Leaving is the release valve, and it is why
`members.active` exists.

Both sides of the gate count only active members, so a departed member's
`finished` row cannot inflate the numerator either —
`TestADepartedMembersFinishDoesNotCountTowardsOpening`.

Leaving also **opens any book the member was the last holdout on**
(`Store.Deactivate`). Walking away must not seal the discussions you were
holding up; that is the exact failure `active` exists to prevent, and
reintroducing it at the moment somebody leaves would be perverse.

Nothing they wrote is deleted, but their **ranking leaves the club canon**
(`AllRankings` is active-only, the same line the vault and the taste matrix
draw). A verdict is the record of a conversation that happened and stays
visible; a ranking is a live opinion, and they are not here to hold it any more
— `TestADepartedMembersRankingLeavesTheClubCanon`.

`seq` counts every member ever, active or not, so nobody inherits a departed
member's colour.

If somebody leaves and wants back in, there is no button. One statement on the
server:

```sh
sqlite3 /var/lib/classics/classics.db "UPDATE members SET active = 1 WHERE name = 'Name';"
```

Be aware that this re-seals every book they have not finished, which is correct
but will surprise people.

## The vault is latched open, and that is the one stored derived fact

Everything else in this app is recomputed. `unlocks` is not, and new members are
the reason.

The live condition is "every active member has finished or abandoned it". A
member joining raises the denominator, so a book that had already opened — whose
verdicts everybody has read, and probably already argued about over dinner —
would silently re-seal. The app does not get to reopen that discussion.

So the fact is written the moment it becomes true, **inside `SetState`, in the
same transaction as the finish**. Not when somebody next loads the page:
otherwise a member joining between the last finish and the first page view would
still re-seal it.

`TestANewMemberCannotReSealAnOpenBook` and
`TestANewMemberStillSealsBooksThatWereNotOpenYet` are the pair that pin this —
the latch must not leak backwards into books that never opened.

### The latch must not become a way to spoil a late joiner

Opening a book and being allowed to read it are **two conditions, not one**, and
collapsing them was a real bug that reached production.

With a fixed roster "the club is done" implied "you are done", so one check did
both jobs. They come apart the moment somebody joins a club that is already
going: two friends finish a book and open it, two more join the following week,
and the latch would have handed the newcomers a full discussion of a book they
had not started.

So `Store.Verdicts` takes a viewer and requires both: the club has opened the
book, **and** the viewer has finished or abandoned it themselves. Both live in
the one statement, so there is no call ordering or forgotten guard that can
bypass either. `TestALateJoinerIsNotSpoiledByADiscussionTheyMissed` is the test
that states the whole situation.

The book page therefore has three states, not two: sealed, open-but-you-have-not-
read-it, and open. The middle one tells a newcomer that a discussion is waiting
for them without revealing anything about it.

## Explaining itself: the "?" beside every heading

Every section carries a `?` that opens a short explanation of what it is for and
when it starts being useful. For most members this is the only documentation
that will ever exist, so `TestEverySectionExplainsItself` fails if a page loses
one or renders an empty one.

It is `<details>`/`<summary>`, not a tooltip or a popover, and not JavaScript.
This host's CSP forbids inline handlers, and a help affordance is the wrong
thing to make depend on a script — this way it is also keyboard operable and
announced correctly for free.

Two details worth keeping:

- The summary is **positioned absolutely** by `.sec-head`, which reserves room
  for it. Opening an explainer must not shove its own heading sideways.
- The visible label is a bare `?`, which is not a label at all to a screen
  reader, so the real one is in a `.vh` span beside it.

Templates cannot build a slice, so the paragraphs are collected by the `para`
template func: `{{template "help" (para "First." "Second.")}}`.

## Narrowing a long list

Two places ask somebody to find one book among a hundred: the shelf, and the
round picker. Both are the same idea, and `app.js` drives them from one
`[data-filter]` handler.

**Every word must match, as a substring of the title or the author.** Requiring
every word is what makes two words useful — `austen pers` narrows to Persuasion
where either alone would not — and substring rather than prefix is because
people remember "mockingbird", not "To Kill a".

Both work with JavaScript off, by different routes:

- **The shelf** search is a real GET form, answered server-side in `getShelf`.
  So it degrades to a page load, and a filtered shelf is a URL you can send
  somebody. Excluded tiles are still rendered, carrying `hidden`, so the script
  can reveal them again without a round trip. With JS the form's submit is
  suppressed, because the list on screen is already the answer.
- **The round picker** is a sized `<select>` listbox whose option text leads
  with the **title**. That ordering is load-bearing: a browser's built-in
  type-ahead matches the start of the option text, and when that was the rank
  number every keystroke walked towards "100. Hard Times" instead of towards a
  book. It is a listbox rather than a dropdown for the related reason that a
  `<select>` closes the moment you type.
  `TestTheRoundPickerIsUsableWithoutJavaScript` fails if a digit returns to the
  front of an option label.

The one asymmetry in the handler: a `<select>` has its options **rebuilt**,
while anything else has its children **hidden**. Hiding would be simpler for
both, but Safari ignores `display: none` on an `<option>` — so filtering by
hiding appears to work everywhere except there, and there it silently does
nothing.

## The Content-Security-Policy shapes half this codebase

`../infra/Caddyfile` sets `default-src 'self'` with **no `'unsafe-inline'`** for
this host. The app sends the identical header itself (`cspPolicy` in
`server.go`), so a violation fails under `go run .` instead of only in
production — where it is invisible to the build, invisible to the deploy, and
visible solely in somebody else's browser console.

Consequences, all of them load-bearing:

- **No `style=""` and no `<style>`, anywhere.** Asserted by
  `TestNoPageCarriesAnInlineStyle` against every page.
- **No inline event handlers.** Which rules out the obvious way to fall back
  from a missing cover image (`onerror`), so the server decides at boot which
  covers exist (`findCovers`) and passes that into the template.
- **Covers are self-hosted**, never hotlinked. `img-src 'self' data:`.
- **The chart is inline SVG.** Geometry travels in `d` and `x1`, which is
  content and passes; every stroke colour is a CSS class. It cannot be
  `<img src="chart.svg">` — a referenced SVG is a separate document that the
  page's stylesheet cannot reach, which would force the palette into
  presentation attributes and fork it from `app.css`.

Every computed presentational value is therefore a **class family with a named
Go counterpart**. They live together in the final section of `app.css`:

| Class family | Emitted by | Breaks if |
|---|---|---|
| `.c0`–`.c9` | `Member.ColourClass()` in `store.go` | A tenth member and no `.c10`: no colour at all |
| `.w0`–`.w20` | `barClass()` in `chart.go` | `barClass` returns a `.w21`: unstyled bar |
| `.s-*` | `shelfTile.StateClass()` in `server.go` | A new state in `schema.sql` with no rule here |

## Finishing is deliberately harder to reach than logging progress

A member ended a book she was a quarter of the way through. The layout invited
it: the only orange button on the page was "I've finished", two lines under an
unstyled "Log it", so the thing that looked like the submit for the progress
form was the thing that ended the book. One-two seconds later the placement
duel appeared, she answered it, and the accident had also written a ranking and
a vote.

So the emphasis is inverted and the distance is real. "Log it" — pressed every
few days, harmless, undone by logging again — carries `.primary`. Finishing and
giving up are behind a `<details class="done">` below a rule, the same
disclosure pattern as the mid-book unit switch, costing one deliberate tap to
reach. `TestFinishingIsNotTheProgressFormsSubmitButton` pins both halves.

**There is still no undo for a finish**, and that is what made the incident
need a hand-written repair on the server rather than a button. The template has
a way back from `abandoned` and none from `finished`. Adding one is not just a
button: an accidental finish leads straight into placing the book, so undoing it
properly has to drop that ranking row and the comparisons behind it, or
`PlanInsertion` replays them and silently re-places the book the moment they
finish for real.

## The phone

Under 40rem the layout changes in one coordinated way, and all of it lives in a
single block at the end of `app.css` rather than beside each component, because
it is one decision spanning four of them.

**The nav becomes a tab bar, and it is the same element moved.** `position:
fixed` takes the `<nav>` out of the header's flow and pins it to the bottom of
the viewport. It is deliberately not a second copy of the six links further down
the markup: that would be two copies for a screen reader as well, and two places
to forget when a section is added.

Why it was needed: the header is `flex-wrap`, and at 390px the six links alone
want about 380px of the 358px available. It wrapped to three rows and ate
roughly 150px before any content.

**`env(safe-area-inset-*)` only reports real numbers because `layout.html` asks
for `viewport-fit=cover`.** Without that they are all zero and the bar sits on
top of the home indicator rather than above it. The same insets pad `.wrap` left
and right, which is what keeps a notch out of the text in landscape.

**Sign out moved to `/account`** and is hidden in the header below 40rem. Six
nav items, a name and a button do not fit on one line, and the name is the half
worth keeping because it is the link to that page.
`TestSigningOutIsReachableFromTheAccountPage` is what stops the hidden button
from becoming the only one.

**`.pace-row` stops insisting on five columns.** Its fixed tracks need about
300px before the bar gets any width at all, which pushed the whole page into
horizontal scroll below ~360px. On a phone it is flex, and the bar wraps onto a
line of its own via `order`.

What Go cannot check here is whether anything scrolls sideways. Drive a headless
Chrome at 320 x 568 and compare
`document.documentElement.scrollWidth` against `clientWidth`: anything above
zero is a fixed-width track that has outgrown the screen.

## Reading now

The strip at the top of the shelf and of My list. Before it, the only routes to
the book somebody actually had open were the round page and a search through a
hundred covers — two taps and a scroll from anywhere.

It is on those two pages because they are what the header links to: the
wordmark goes to the shelf from every page, so the open book is one tap from
anywhere. It is *above* "My hundred" rather than in it, because that list is a
ranking of finished books and a book in progress has no position in it yet.

Both handlers already load the viewer's shelf, so it costs one `LatestPage` per
open book — in practice one.

**The order is set explicitly, and that is not decoration.** `Shelf` returns a
map, so ranging over it into the view deals the strip a different order on every
reload for anybody reading two books at once.
`TestTheReadingNowStripKeepsItsOrder` fails without the sort, which was
confirmed by removing it.

## The home screen

The app is used on phones, so it ships what the two platforms need to install
it: `site.webmanifest`, an `apple-touch-icon`, and a pair of `theme-color` tags.
Three things about that are not obvious.

**The mark carries no corner radius of its own.** iOS and Android apply their
own mask. A pre-rounded square gets rounded twice and shows dark corners against
the wallpaper. For the same reason it is opaque edge to edge: iOS ignores
transparency on a touch icon, and a wallpaper can be any colour.

**`apple-touch-icon` is a separate declaration from the manifest's icons**, and
a PNG, because iOS will not accept an SVG there and prefers that link over
anything the manifest says. The manifest's `maskable` entry is a *different
drawing* — `icon-maskable.svg`, with the bookmark detached from the top edge,
because a maskable icon may be cropped to any shape inside the outer 20% and a
mark running off the edge cannot survive that.

**`theme-color` is two tags with `media` queries**, because this app follows the
system scheme and a manifest carries only one colour. They paint the status bar
area, so they match `--panel` rather than `--bg`: the header sits directly below
it.

The one that can actually break: **the manifest sets its own `Content-Type` in
`routes()`**. Nothing in that path knows what a `.webmanifest` is — Go's builtin
mime table has no entry and the `scratch` runtime image has no `/etc/mime.types`
— and served as `text/plain` it is discarded under `nosniff`, leaving no symptom
but an icon that never appears. `mime.AddExtensionType` would also work, and
would have been the worse choice: the mime table is ambient, the `golang` image
*is* Debian and *does* carry `/etc/mime.types` with this type in it, so a test
would pass whether the app registered anything or not and only production would
be wrong. `TestTheManifestIsServedAsAManifest` is a real guard only because the
header is set explicitly.

## Things that will bite you

- **A new environment variable must be added in three places**: `main.go`,
  `.env.example`, **and the `environment:` block in `compose.yaml`**. Missing
  the third fails silently — the value never reaches the container, so the app
  sees its default forever.
- **Timestamps are fixed-width UTC text** (`2006-01-02T15:04:05.000Z`), which is
  what makes lexicographic order chronological. **Always break ties on `id`.**
  Millisecond precision means two rows written in the same millisecond compare
  equal, and `ORDER BY at` alone then returns them arbitrarily — which shipped
  as `LatestPage` returning the wrong reading.
- **`SaveRanking` rewrites a member's whole list** inside one transaction. Do not
  "optimise" it into an incremental `UPDATE ... SET position = position + 1`:
  SQLite does not promise the order it applies updates in, so the intermediate
  states collide with the unique index on `(member_id, position)`.
- **`schema.sql` runs in full at every boot** and every statement is
  `IF NOT EXISTS`, so a new *table* is free and a new *column* on an existing
  table is a silent no-op. Add the column to `schema.sql` **and** to
  `addedColumns` in `store.go`, which ALTERs it in if a live database is missing
  it. See the note below.
- **There is no roster variable.** Members sign themselves up. `CLASSICS_INVITE`
  gates that page and nothing else; changing it later is free and does not
  affect anybody who has already joined.
- **`CLASSICS_SECURE_COOKIES=0` is required for local development** over plain
  HTTP. Without it the cookie is never sent back and nobody can stay logged in.
- **`docker compose up -d` does not recreate a container when only `.env`
  changed.** Use `--force-recreate`.
- Expect **roughly one cover in six to be wrong or missing** after running
  `fetchmeta`. A search API asked for *Dracula* will cheerfully return a 2003
  reprint. This is why `fetchmeta` never writes to `books.json` and only reports
  year disagreements for a human to judge.

## Testing

Real SQLite in `t.TempDir()`, the real hundred-book catalogue, and every HTTP
test driven through `srv.ServeHTTP` so it passes through the actual middleware
and the actual CSP header. No mocks.

Test names are sentences stating the invariant they defend, and this document
cites the important ones by name beside the rule each protects.

```sh
# the container one-liner above, or just the tests:
docker run --rm -v "$PWD":/src -w /src -v classics-gocache:/cache \
  -e GOPATH=/cache/go -e GOCACHE=/cache/build -e HOME=/tmp \
  --user "$(id -u):$(id -g)" golang:1.25 go test ./...
```

Running it for real:

```sh
CLASSICS_SECRET=dev CLASSICS_INVITE=hello \
CLASSICS_SECURE_COOKIES=0 CLASSICS_DB=/tmp/dev.db go run .
```

What Go's tests cannot reach, and what to check by hand in a browser after any
change to the stylesheet or the chart: that the console is free of
`Refused to ...` / `Content Security Policy`, that every `path.series` has a
non-zero `getTotalLength()`, and that the shelf grid does not reflow mid-scroll
on iOS.

## Deployment

`classics.leonardzimdars.com`, container on `127.0.0.1:8082`, behind Caddy.
`../games` has 8080 and `../drinks` has 8081; nothing reconciles those, so the
allocation is recorded in `../CLAUDE.md`. Two apps claiming one port means one
container restart-loops while the other serves perfectly — the symptom reads as
"the new app is down", not "there is a conflict".

`./deploy.sh` reads the server address from `../infra`'s Terraform state rather
than hardcoding it, so a server rebuild needs no edit here. The cost: a
standalone clone can build and run but cannot deploy.

Three things exist only on the server, are in no repository, and **do not
survive a rebuild**. All three are documented in the header of `deploy.sh`:

1. `/var/lib/classics`, owned by uid `10001` — the unprivileged user inside the
   `scratch` image, numeric because there is no `/etc/passwd` to resolve a name
   against. cloud-init does not create it, and without it the container
   restart-loops on "unable to open database file".
2. `/opt/classics/.env`, holding `CLASSICS_SECRET` and `CLASSICS_INVITE`.
   `deploy.sh` excludes it from the rsync so a deploy cannot clobber it. Losing
   the secret costs everybody a re-login; losing the invite code costs nothing,
   because it only gates new sign-ups.
3. The database itself. Back it up with `scp`, **and take the `-wal` file too**.

Adding the subdomain: put `classics` in `local.web_records` in `../infra/dns.tf`,
apply, then **confirm the name resolves against the authoritative nameserver
before** adding the site block to `../infra/Caddyfile` — Caddy asks Let's Encrypt
for a certificate the instant the hostname appears in its config, and failed
validations are rate-limited to five per hostname per hour.

```sh
dig +short @hydrogen.ns.hetzner.com classics.leonardzimdars.com A
```

## Not built, deliberately

- **Per-book discussion threads.** The vault reveal is the discussion opener;
  the discussion itself happens in person, which is the entire point of the club.
- **A quotes wall, coverage stats, a next-pick vote.** All cheap to add later.
  None of them affect the schema beyond a new table.
- **Live updates.** Reading is slow. Nothing here changes while you watch it.
- **Any derived value stored**, apart from `rankings`, which is argued above.
  Elo, the club canon, agreement scores and the projection are all recomputed per
  request over a dataset of a hundred books and six people.
- **A migration framework.** `addedColumns` in `store.go` adds a missing column
  and does nothing else: no version table, no ordering, no down migrations. It
  exists because this app went live and now holds reading history that cannot be
  recreated, so "re-seed from empty" stopped being an answer. Anything more
  involved than adding a column is a hand-written statement on the server.
  `TestTheColumnMigrationRunsOnADatabaseThatPredatesIt` builds a pre-migration
  database and opens it.
