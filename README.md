# classics

A private book club working through [Penguin's 100 must-read classics][list],
as voted for by Penguin's readers.

Each member ranks the hundred against each other by pairwise comparison; those
rankings aggregate into the club's own canon, which you can then set against
Penguin's. Notes on a book stay sealed until the last member finishes it, and
notes pinned to a point in the text appear to each reader only once they get
there — so nothing here can spoil a book for somebody who is behind.

Live at <https://classics.leonardzimdars.com>. Six people, one password each.

[list]: https://www.penguin.co.uk/discover/articles/100-must-read-classic-books

## What it does

- **The shelf.** All hundred covers, marked with where you are in each, and a
  search that narrows by title or author as you type.
- **Reading.** Log roughly where you are — by page, or by **percent** if you are
  on a Kindle or an audiobook and have no page numbers to report. Switching
  part-way through converts what you have already logged.
- **Marginalia.** Pin a thought to a point in the text. Everybody else sees it
  only once they have read that far, in *their* page numbers, so you can react
  to a twist on page 200 without spoiling anybody.
- **Verdicts.** Your overall take, sealed until the last member finishes the
  book. Then everybody's unseals at once, and that is what opens the discussion.
- **Duels.** Finishing a book leads into about six either/or comparisons that
  place it exactly in your list. Arrow keys work.
- **Your hundred, and ours.** Your order, the club's average of everyone's, and
  the per-book gap against Penguin's reader vote.
- **Taste.** How closely each pair of members agrees, plus the books the club
  cannot agree on at all.
- **Rounds.** One book, a soft target date, everyone's pace, and an estimate of
  when at this rate you finish all hundred.

Every section has a **?** that explains what it is for and when it starts being
useful. With one book read, half of this is deliberately still quiet — a taste
score from three shared books would be noise that reads like a fact.

## Joining

There is no roster to configure and no administrator. Everybody signs themselves
up with a name, a password of their own, and the club's invite code
(`CLASSICS_INVITE`), which you share in the group chat.

Per-member passwords rather than one shared one, because the sealed verdicts are
only sealed if nobody can sign in as somebody else. There is no password reset.

A member can close their own account at `/account`. That matters more than it
looks: a book's notes open only once *every* member is done with it, so an
account nobody uses would hold up every discussion from then on.

## Running it locally

Needs Go 1.25, or Docker if you would rather not install it.

```sh
CLASSICS_SECRET=dev \
CLASSICS_INVITE=hello \
CLASSICS_SECURE_COOKIES=0 \
CLASSICS_DB=/tmp/dev.db \
go run .
```

No Go installed? Everything runs in a container — see `AGENTS.md`.

Then <http://localhost:8082>, and sign up with the invite code above. Everyone
signs themselves up — there is no roster to configure and no administrator.

`CLASSICS_SECURE_COOKIES=0` is required over plain HTTP — otherwise the browser
never sends the cookie back and you cannot stay logged in.

## Configuration

Everything is an environment variable. In production they live in
`/opt/classics/.env` on the server; see `.env.example`.

| Variable | Default | What it is |
|---|---|---|
| `CLASSICS_SECRET` | — | **Required.** Signs session cookies. `openssl rand -hex 32` |
| `CLASSICS_INVITE` | — | **Required.** The code needed to create an account. Share it in the group chat |
| `CLASSICS_ADDR` | `:8082` | Listen address |
| `CLASSICS_DB` | `classics.db` | Path to the SQLite file |
| `CLASSICS_TZ` | `Europe/Berlin` | Timezone for every date shown |
| `CLASSICS_SECURE_COOKIES` | `1` | Set `0` for local plain HTTP |
| `CLASSICS_CSP` | `1` | Send the production Content-Security-Policy locally too |

## Cover images

Covers live in `static/covers/` as `001.jpg`–`100.jpg`, numbered by the book's
rank, and are committed so the app has no runtime dependency on anything.

```sh
go run ./tools/fetchmeta           # fetch whatever is missing
go run ./tools/fetchmeta -only 57  # just one, after deleting a bad match
```

A missing cover is not an error — the shelf draws a typographic tile instead.
Expect to replace a handful by hand: search APIs will happily return a cover for
the wrong edition, or for a study guide.

## Tests

```sh
go test ./...
```

There is no CI. `AGENTS.md` has the container one-liner for a machine with no Go
installed, along with the architecture, the reasoning behind the ranking design,
and everything about deployment that is not in `deploy.sh`.

## Deploying

```sh
./deploy.sh
```

Reads the server address from the sibling `../infra` repository, uploads source,
builds on the server and verifies `/healthz` from both inside and outside. One-time
server setup is documented in the script's own header; read it before the first
deploy.
