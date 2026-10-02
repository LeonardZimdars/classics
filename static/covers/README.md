Cover images, named `NNN.jpg` by the book's id (which equals Penguin's rank).
Fetch them with `go run ./tools/fetchmeta` from the repository root.

A missing file is not an error. The app checks which ones exist at boot and
renders a typographic tile for the rest — it cannot decide that in the browser
with an `onerror` fallback, because this host's CSP blocks inline handlers. See
the note at the top of `../app.css`.

Fifteen are deliberately absent:

  - Six had no cover in Open Library at all:
      002 One Hundred Years of Solitude, 015 Moby-Dick,
      031 Huckleberry Finn, 057 The Diary of a Nobody,
      058 Anna Karenina, 084 The Castle
  - Eight were 128px or narrower, which looks worse scaled up to the 160px
      display width than a clean tile does:
      008, 039, 061, 063, 064, 074, 082, 087
  - 099 White Nights matched a Signet omnibus fronted by Notes from
      Underground — the right text, the wrong book's cover.

To replace one, drop a JPEG in by hand (roughly 2:3, at least 250px wide) or
re-run `go run ./tools/fetchmeta -only <rank>` after deleting the bad file.
