package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

// Per-member passwords, not a shared club password.
//
// This is more machinery than a group of six needs for anything except one
// feature, and that feature is the point of the app: a sealed verdict is only
// sealed if nobody else can read it early. A shared password plus a "who are
// you?" screen would let any member open any other member's note by claiming
// to be them, which does not weaken the vault so much as delete it.
//
// So: one account each, argon2id, and a signed cookie carrying the member id.

const (
	sessionCookie = "classics_session"
	sessionTTL    = 365 * 24 * time.Hour

	// The MAC covers this string too. Without a scope, a token minted for one
	// purpose would verify for another if a second signed cookie is ever
	// added — the classic way this kind of scheme quietly breaks later.
	sessionScope = "session"

	// A group this size behind one or two home connections cannot be rate
	// limited per IP without locking out the whole club, so the window is
	// global. Fifteen a minute is far above honest fat-fingering and far below
	// useful for guessing.
	failureLimit  = 15
	failureWindow = time.Minute
)

// argon2id parameters. 64 MiB per attempt is affordable because logins are
// rare — six people, once a year each, given the cookie lifetime.
const (
	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
	argonSaltLen = 16
)

var (
	// ErrWrongPassword is returned for a bad password and for an unknown
	// member alike. The caller must not distinguish them in what it renders:
	// "no such member" tells an attacker the roster.
	ErrWrongPassword = errors.New("wrong name or password")
	ErrThrottled     = errors.New("too many attempts, wait a minute")
	ErrWrongInvite   = errors.New("that is not the club's invite code")
	ErrWeakPassword  = errors.New("use at least 8 characters")
)

type Auth struct {
	secret []byte
	invite string // the code required to create an account
	secure bool   // false only for local development over plain HTTP

	mu       sync.Mutex
	failures []time.Time
}

func NewAuth(secret, invite string, secure bool) *Auth {
	return &Auth{secret: []byte(secret), invite: invite, secure: secure}
}

// CheckInvite gates sign-up.
//
// It shares the login throttle, because without that the invite code is the one
// thing in this app somebody can stand outside and guess at — and guessing it
// right is worse than guessing a password: it does not read anybody's notes, but
// it does add a member who never finishes a book and therefore seals every
// discussion the club has from then on.
func (a *Auth) CheckInvite(code string) error {
	if !a.allow() {
		return ErrThrottled
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(code)), []byte(a.invite)) != 1 {
		a.recordFailure()
		return ErrWrongInvite
	}
	return nil
}

// HashPassword produces a self-describing argon2id string. The parameters
// travel with the hash so raising them later does not invalidate what is
// already stored — Verify reads the cost from the stored value, not from the
// constants above.
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("argon2id$%d$%d$%d$%s$%s",
		argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// VerifyPassword recomputes with the cost recorded in the stored hash.
func VerifyPassword(stored, password string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 6 || parts[0] != "argon2id" {
		return false
	}
	memory, err1 := strconv.ParseUint(parts[1], 10, 32)
	timeCost, err2 := strconv.ParseUint(parts[2], 10, 32)
	threads, err3 := strconv.ParseUint(parts[3], 10, 8)
	salt, err4 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err5 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, uint32(timeCost), uint32(memory), uint8(threads), uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// Login checks a password against a member.
//
// m is nil for a name nobody has signed up with, and that case is deliberately
// indistinguishable from a wrong password: both return ErrWrongPassword, and
// both spend about the same time doing it. Otherwise the login form doubles as
// a way to enumerate who is in the club.
func (a *Auth) Login(m *Member, password string) error {
	if !a.allow() {
		return ErrThrottled
	}
	if m == nil || password == "" {
		// Burn a real argon2 computation so an unknown name is not detectable
		// by how quickly it comes back.
		_ = argon2.IDKey([]byte(password), make([]byte, argonSaltLen), argonTime, argonMemory, argonThreads, argonKeyLen)
		a.recordFailure()
		return ErrWrongPassword
	}
	if !VerifyPassword(m.PasswordHash, password) {
		a.recordFailure()
		return ErrWrongPassword
	}
	return nil
}

// minPasswordLen is low on purpose. This guards six friends' reading notes
// behind an invite-only sign-up page, and a rule strict enough to be annoying
// gets written on a sticky note instead.
const minPasswordLen = 8

func CheckPasswordStrength(password string) error {
	if len([]rune(password)) < minPasswordLen {
		return ErrWeakPassword
	}
	return nil
}

func (a *Auth) allow() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prune()
	return len(a.failures) < failureLimit
}

func (a *Auth) recordFailure() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prune()
	a.failures = append(a.failures, time.Now())
}

// prune drops expired attempts, filtering in place so the slice does not grow
// without bound.
func (a *Auth) prune() {
	cutoff := time.Now().Add(-failureWindow)
	kept := a.failures[:0]
	for _, t := range a.failures {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	a.failures = kept
}

// sign produces "<memberID>.<expiry unix>.<hmac>". The member id is in clear
// text — it is not a secret, and the MAC is what makes it unforgeable.
func (a *Auth) sign(memberID int64, expiry time.Time) string {
	payload := strconv.FormatInt(memberID, 10) + "." + strconv.FormatInt(expiry.Unix(), 10)
	return payload + "." + a.mac(payload)
}

func (a *Auth) mac(payload string) string {
	m := hmac.New(sha256.New, a.secret)
	m.Write([]byte(sessionScope))
	m.Write([]byte{0})
	m.Write([]byte(payload))
	return hex.EncodeToString(m.Sum(nil))
}

// Session returns the member id carried by a valid, unexpired cookie.
func (a *Auth) Session(r *http.Request) (int64, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return 0, false
	}
	idStr, rest, ok := strings.Cut(c.Value, ".")
	if !ok {
		return 0, false
	}
	expStr, sig, ok := strings.Cut(rest, ".")
	if !ok {
		return 0, false
	}
	// Compare the MAC before trusting either field. Parsing first would be
	// harmless here, but checking the signature first is the habit that keeps
	// it harmless when a field later feeds a query.
	if !hmac.Equal([]byte(sig), []byte(a.mac(idStr+"."+expStr))) {
		return 0, false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || !time.Now().Before(time.Unix(exp, 0)) {
		return 0, false
	}
	id := atoi64(idStr)
	if id <= 0 {
		return 0, false
	}
	return id, true
}

func (a *Auth) SetSession(w http.ResponseWriter, memberID int64) {
	expiry := time.Now().Add(sessionTTL)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    a.sign(memberID, expiry),
		Path:     "/",
		Expires:  expiry,
		MaxAge:   int(sessionTTL / time.Second),
		HttpOnly: true,
		Secure:   a.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (a *Auth) ClearSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   a.secure,
		SameSite: http.SameSiteLaxMode,
	})
}
