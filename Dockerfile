# Two stages: build with the toolchain, ship without it.
#
# The result is about 15 MB and contains the binary and nothing else — no shell,
# no package manager, no libc. Everything the app serves (templates, stylesheet,
# script, the catalogue, the covers) is embedded in the binary itself, so there
# is nothing to copy in and nothing to get out of sync with the code.

FROM golang:1.25-alpine AS build
WORKDIR /src

# Dependencies before source, so editing a .go file does not re-download them.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# CGO_ENABLED=0 is what makes the scratch stage below possible, and it is only
# possible at all because the SQLite driver is pure Go (modernc.org/sqlite).
# Swapping in mattn/go-sqlite3 would quietly require a whole base image.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags='-s -w' -o /out/classics .

FROM scratch

COPY --from=build /out/classics /classics

# Numeric, because scratch has no /etc/passwd for a name to resolve against.
# The same uid must own /var/lib/classics on the host or the app cannot open its
# database — see the header of deploy.sh.
USER 10001:10001

EXPOSE 8082

# No HEALTHCHECK on purpose: Docker's healthcheck runs a command inside the
# container, and there is no shell or curl in here to run. The deploy script
# checks /healthz from the host instead, which is a better test anyway — it goes
# through the published port.
ENTRYPOINT ["/classics"]
