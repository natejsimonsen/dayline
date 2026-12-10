package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/natejsimonsen/dayline/internal/store"
)

const (
	// LinkLasts is how long an invitation works.
	LinkLasts   = 7 * 24 * time.Hour
	cookieName  = "__Host-dayline"       // __Host- makes browsers insist on HTTPS
	loginCookie = "__Host-dayline-login" // remembers a sign-in while the person is away at Google or GitHub
)

// NewSecret returns a random secret and the hash of it that gets stored.
func NewSecret() (secret, hash string) {
	b := make([]byte, 32)
	rand.Read(b) // never fails; see crypto/rand
	secret = base64.RawURLEncoding.EncodeToString(b)
	return secret, Hash(secret)
}

// Hash is what's stored in place of a secret.
func Hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// SignedIn returns the person a request's cookie belongs to, or 0.
func SignedIn(db *store.Store, r *http.Request) int64 {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return 0
	}
	user, err := db.SessionUser(r.Context(), Hash(cookie.Value))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.ErrorContext(r.Context(), "checking sign-in", "error", err)
	}
	return user
}

// SetSession sets the sign-in cookie. A negative lasts clears it.
func SetSession(w http.ResponseWriter, value string, lasts time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: value, Path: "/", MaxAge: int(lasts.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

// SignOut ends the request's session, if any, and clears its cookie.
func SignOut(db *store.Store, w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(cookieName); err == nil {
		db.EndSession(r.Context(), Hash(cookie.Value))
	}
	SetSession(w, "", -time.Second)
}

func setLoginCookie(w http.ResponseWriter, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: loginCookie, Value: value, Path: "/", MaxAge: seconds,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}
