Cover images, named `NNN.jpg` by the book's **id** — which is no longer its
rank. The two were the same number until the catalogue was corrected against
Penguin's published list, which moved 57 of the hundred; ids stayed put because
every shelf row, reading, note and placement references one, and because these
filenames do. See `../../AGENTS.md` § *The catalogue*.

Fetch them with `go run ./tools/fetchmeta` from the repository root, or one at a
time with `go run ./tools/fetchmeta -only <id>` — the flag takes an id, not a
rank.

A missing file is not an error. The app checks which ones exist at boot and
renders a typographic tile for the rest — it cannot decide that in the browser
with an `onerror` fallback, because this host's CSP blocks inline handlers. See
the note at the top of `../app.css`.

Seventeen are deliberately absent:

  - Eight have no cover in Open Library at all:
      002 One Hundred Years of Solitude, 015 Moby-Dick,
      031 Huckleberry Finn, 057 The Diary of a Nobody,
      058 Anna Karenina, 069 Don Quixote, 084 The Castle,
      099 White Nights
  - Eight were 128px or narrower, which looks worse scaled up to the 160px
      display width than a clean tile does:
      008, 039, 061, 063, 064, 074, 082, 087
  - 098 The Woman in White came back at 128 x 198 on the same threshold, after
      that id was reassigned during the catalogue correction.

To replace one, drop a JPEG in by hand (roughly 2:3, at least 250px wide) or
re-run `go run ./tools/fetchmeta -only <id>` after deleting the bad file.

Open Library's search is unreliable in bursts — a run of fetches will throw
`TLS handshake timeout` or a bare `EOF` at a few of them. Those are transient;
re-running the same `-only <id>` a moment later usually works. "no cover found"
is the real answer.
