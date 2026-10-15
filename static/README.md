The app mark, and the files the home screen needs.

`icon.svg` is the master and the only thing to edit. Everything else here is
rasterized from it, so a change to the artwork means re-running the command
below rather than touching a PNG by hand.

## Re-rasterizing

Go is not installed on the development machine and neither is a rasterizer, so
this runs in a throwaway container — the same shape as the build one-liner in
`../AGENTS.md`. From this directory:

```sh
docker run --rm -v "$PWD":/w -w /w alpine:3.20 sh -c '
apk add --no-cache rsvg-convert imagemagick >/dev/null
set -e
rsvg-convert -w 180 -h 180 icon.svg          -o apple-touch-icon.png
rsvg-convert -w 192 -h 192 icon.svg          -o icon-192.png
rsvg-convert -w 512 -h 512 icon.svg          -o icon-512.png
rsvg-convert -w 512 -h 512 icon-maskable.svg -o icon-maskable-512.png
for f in apple-touch-icon icon-192 icon-512 icon-maskable-512; do
  magick "$f.png" -background white -alpha remove -alpha off -strip "$f.png"
done'
```

The Alpine package is `rsvg-convert`, not `librsvg` — `librsvg` installs the
library without the command.

The alpha channel is stripped because iOS ignores transparency and composites a
touch icon on its own ground. The artwork is opaque everywhere, so this changes
nothing visually and only makes the files smaller.

## What each file is for

| File | Who reads it |
|---|---|
| `icon.svg` | The browser tab, and the manifest's scalable entry |
| `icon-maskable.svg` | Master for the maskable PNG; not served to anything directly |
| `apple-touch-icon.png` | iOS, for *Add to Home Screen*. iOS will not accept SVG here |
| `icon-192.png`, `icon-512.png` | `site.webmanifest`, for Android and desktop installs |
| `icon-maskable-512.png` | Android launchers, which crop an icon to their own shape |

## Three constraints the artwork is built around

**No corner radius of its own.** iOS and Android apply their own mask. A
pre-rounded square gets rounded twice and shows dark corners against the
wallpaper.

**Opaque, edge to edge.** iOS ignores transparency on a touch icon, and a home
screen wallpaper can be any colour, so the mark may not rely on the ground
behind it.

**The maskable variant detaches the bookmark from the top edge.** A maskable
icon may be cropped to any shape inside the outer 20%, so the mark has to sit
within the centred circle of 80% diameter. A ribbon hanging off the top edge
cannot. The band still bleeds in that file, because it is ground rather than
mark and losing its ends to a crop costs nothing.

## Why the manifest names its own content type

`site.webmanifest` is served by the app's own static handler, and nothing in
that path knows what a `.webmanifest` is: Go's builtin mime table has no entry,
and the runtime image is `scratch`, so there is no `/etc/mime.types` behind it
either. Served as `text/plain` it is discarded under
`X-Content-Type-Options: nosniff`, and the only symptom is a home screen icon
that never appears — the build is happy, the deploy is happy, the app logs
nothing.

So `routes()` gives the manifest its own pattern and sets the header itself,
rather than calling `mime.AddExtensionType`. Both work in production, but the
mime table is **ambient**: the `golang` image is Debian and does carry
`/etc/mime.types` with this type in it, so a test would resolve the right answer
whether the app registered anything or not, and only production would be wrong.
Setting the header explicitly makes every environment agree, which is what makes
`TestTheManifestIsServedAsAManifest` a real guard rather than a reassuring one.
