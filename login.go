package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Login signs people in with Google or GitHub. Having an account there isn't
// enough to get in: the first time, it takes an invitation. The only exception
// is the owner's own account.
//
// Until one of them is set up, invitations alone sign people in (people.go).
// Google is set up by putting GOOGLE_CLIENT_ID and _SECRET in the environment;
// GitHub with a button in Dayline (see setUp).
type Login struct {
	store      *Store
	address    string // Dayline's public address
	ownerEmail string

	mu         sync.Mutex
	google     app
	github     app
	githubUser string // the owner's id at GitHub
	setupState string // proves a visit from GitHub is the end of a setup we started
	setupUntil time.Time

	urls loginURLs
}

type app struct{ id, secret string }

type loginURLs struct{ googleAuth, googleToken, githubAuth, githubToken, githubAPI, githubNew string }

var realURLs = loginURLs{
	googleAuth: "https://accounts.google.com/o/oauth2/v2/auth", googleToken: "https://oauth2.googleapis.com/token",
	githubAuth: "https://github.com/login/oauth/authorize", githubToken: "https://github.com/login/oauth/access_token",
	githubAPI: "https://api.github.com", githubNew: "https://github.com/settings/apps/new",
}

func NewLogin(ctx context.Context, store *Store) (*Login, error) {
	l := &Login{store: store, urls: realURLs,
		address:    strings.TrimRight(os.Getenv("PUBLIC_URL"), "/"),
		ownerEmail: os.Getenv("OWNER_LOGIN"),
		google:     app{os.Getenv("GOOGLE_CLIENT_ID"), os.Getenv("GOOGLE_CLIENT_SECRET")},
	}
	saved, err := store.Settings(ctx)
	l.github = app{saved["github_id"], saved["github_secret"]}
	l.githubUser = saved["github_owner"]
	return l, err
}

// ways lists how people can sign in: "google", "github", both or neither.
func (l *Login) ways() []string {
	ways := []string{}
	if l == nil || l.address == "" {
		return ways
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.google.id != "" && l.google.secret != "" {
		ways = append(ways, "google")
	}
	if l.github.id != "" && l.github.secret != "" {
		ways = append(ways, "github")
	}
	return ways
}

func (l *Login) app(way string) (app, bool) {
	for _, w := range l.ways() {
		if w == way {
			l.mu.Lock()
			defer l.mu.Unlock()
			if way == "google" {
				return l.google, true
			}
			return l.github, true
		}
	}
	return app{}, false
}

func (l *Login) callback(way string) string { return l.address + "/auth/" + way + "/callback" }

const loginCookie = "__Host-dayline-login" // remembers a sign-in while the person is away at Google or GitHub

func setLoginCookie(w http.ResponseWriter, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: loginCookie, Value: value, Path: "/", MaxAge: seconds,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

// start sends someone to Google or GitHub. The invite parameter is their
// invitation, if any.
func (l *Login) start(w http.ResponseWriter, r *http.Request) {
	way := r.PathValue("way")
	app, ok := l.app(way)
	if !ok || slowDown(r, "join", 30) != nil {
		http.Redirect(w, r, "/#/sign-in-failed", http.StatusSeeOther)
		return
	}
	state, _ := newSecret()
	nonce, _ := newSecret()
	verifier, _ := newSecret()
	invite := r.URL.Query().Get("invite")
	if strings.Contains(invite, ".") || len(invite) > 100 {
		invite = ""
	}
	setLoginCookie(w, strings.Join([]string{way, state, nonce, verifier, invite}, "."), 600)
	challenge := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id": {app.id}, "redirect_uri": {l.callback(way)}, "response_type": {"code"}, "state": {state}, "prompt": {"select_account"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}
	to := l.urls.githubAuth
	if way == "google" {
		to = l.urls.googleAuth
		q.Set("scope", "openid email")
		q.Set("nonce", nonce)
	}
	http.Redirect(w, r, to+"?"+q.Encode(), http.StatusSeeOther)
}

// finish receives someone coming back.
func (l *Login) finish(w http.ResponseWriter, r *http.Request) {
	page := "/#/signed-in"
	session, err := l.signIn(r)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		page = "/#/not-invited"
	case err != nil:
		slog.WarnContext(r.Context(), "sign-in failed", "error", err)
		page = "/#/sign-in-failed"
	default:
		setCookie(w, session, stayIn)
	}
	setLoginCookie(w, "", -1)
	http.Redirect(w, r, page, http.StatusSeeOther)
}

// signIn checks who someone is and starts a session. The error is
// sql.ErrNoRows if they have no account here and no working invitation.
func (l *Login) signIn(r *http.Request) (session string, err error) {
	way := r.PathValue("way")
	app, ok := l.app(way)
	if !ok {
		return "", errors.New("not set up")
	}
	cookie, err := r.Cookie(loginCookie)
	if err != nil {
		return "", errors.New("took too long, or cookies are off")
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 5 || parts[0] != way {
		return "", errors.New("bad cookie")
	}
	state, nonce, verifier, invite := parts[1], parts[2], parts[3], parts[4]
	q := r.URL.Query()
	// The state proves this browser is the one that started, so nobody can be
	// tricked into signing in as someone else.
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
		return "", errors.New("state doesn't match")
	}
	if q.Get("code") == "" {
		return "", errors.New("cancelled") // not q.Get("error"), which anyone could put in the log
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	form := url.Values{"client_id": {app.id}, "client_secret": {app.secret}, "redirect_uri": {l.callback(way)},
		"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "code_verifier": {verifier}}
	var account string
	var isOwner bool
	if way == "google" {
		account, isOwner, err = l.askGoogle(ctx, form, nonce)
	} else {
		account, isOwner, err = l.askGitHub(ctx, form)
	}
	if err != nil {
		return "", err
	}
	session, hash := newSecret()
	if isOwner {
		return session, l.store.StartSession(r.Context(), hash, ownerID)
	}
	return session, l.store.AccountSession(r.Context(), way, account, hashOf(invite), hash)
}

// askGoogle trades Google's code for the account's id.
func (l *Login) askGoogle(ctx context.Context, form url.Values, nonce string) (account string, isOwner bool, err error) {
	var reply struct {
		IDToken string `json:"id_token"`
	}
	if err := call(ctx, "POST", l.urls.googleToken, "", form, &reply); err != nil {
		return "", false, err
	}
	// This came straight from Google over HTTPS, so its signature doesn't need
	// checking (OpenID Connect Core, 3.1.3.7). Everything else does.
	parts := strings.Split(reply.IDToken, ".")
	if len(parts) != 3 {
		return "", false, errors.New("google sent no identity")
	}
	claims, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return "", false, err
	}
	var who struct {
		Sub           string `json:"sub"` // Google's permanent id for the account
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Issuer        string `json:"iss"`
		Audience      string `json:"aud"`
		Expires       int64  `json:"exp"`
		Nonce         string `json:"nonce"`
	}
	if err := json.Unmarshal(claims, &who); err != nil {
		return "", false, err
	}
	switch {
	case who.Issuer != "https://accounts.google.com" && who.Issuer != "accounts.google.com":
		err = errors.New("identity isn't from google")
	case who.Audience != form.Get("client_id"):
		err = errors.New("identity is for another site")
	case who.Expires < time.Now().Unix():
		err = errors.New("identity has expired")
	case who.Nonce != nonce:
		err = errors.New("identity is from another sign-in")
	case who.Sub == "":
		err = errors.New("identity is empty")
	}
	return who.Sub, who.EmailVerified && l.ownerEmail != "" && strings.EqualFold(who.Email, l.ownerEmail), err
}

// askGitHub trades GitHub's code for the account's id.
func (l *Login) askGitHub(ctx context.Context, form url.Values) (account string, isOwner bool, err error) {
	var reply struct {
		Token string `json:"access_token"`
		Error string `json:"error"`
	}
	if err := call(ctx, "POST", l.urls.githubToken, "", form, &reply); err != nil {
		return "", false, err
	}
	if reply.Token == "" {
		return "", false, fmt.Errorf("github refused: %s", reply.Error)
	}
	var who struct {
		ID int64 `json:"id"` // permanent, unlike the username
	}
	if err := call(ctx, "GET", l.urls.githubAPI+"/user", reply.Token, nil, &who); err != nil {
		return "", false, err
	}
	if who.ID <= 0 {
		return "", false, errors.New("github sent no identity")
	}
	account = strconv.FormatInt(who.ID, 10)
	l.mu.Lock()
	defer l.mu.Unlock()
	return account, account == l.githubUser, nil
}

// call makes a request and decodes the JSON that comes back.
func call(ctx context.Context, method, to, token string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, to, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Dayline")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach %s", req.URL.Host)
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("%s answered %s", req.URL.Host, res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out)
}

// ---- setting up GitHub, which can make the app we need from a form

var setupPage = template.Must(template.New("").Parse(`<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign in with GitHub</title><link rel="stylesheet" href="/app.css">
<main class="setup"><h1>Sign in with GitHub</h1>
<p>GitHub will ask you to create an app. Press the green button there, and friends can sign in with their GitHub accounts. The app can't see anyone's code.</p>
<form method="post" action="{{.To}}?state={{.State}}"><input type="hidden" name="manifest" value="{{.Manifest}}"><button class="primary">Continue to GitHub</button></form>
</main></html>`))

// setUp shows the owner a button that asks GitHub to create an app.
func (l *Login) setUp(w http.ResponseWriter, r *http.Request) {
	if l == nil || l.address == "" {
		http.Error(w, "Set PUBLIC_URL first.", http.StatusConflict)
		return
	}
	state, _ := newSecret()
	l.mu.Lock()
	l.setupState, l.setupUntil = state, time.Now().Add(time.Hour)
	l.mu.Unlock()
	manifest, err := json.Marshal(map[string]any{
		"name": "Dayline " + hashOf(state)[:6], // has to be unlike any other app's
		"url":  l.address, "redirect_url": l.address + "/auth/github/created", "callback_urls": []string{l.callback("github")},
		"hook_attributes":     map[string]any{"url": l.address, "active": false},
		"public":              true, // or only the owner could sign in
		"default_permissions": map[string]string{}, "default_events": []string{},
	})
	if err != nil {
		http.Error(w, "Something broke on the server", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'self'; form-action https://github.com; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	setupPage.Execute(w, map[string]string{"To": l.urls.githubNew, "State": state, "Manifest": string(manifest)})
}

// created receives the owner coming back from GitHub with a new app.
func (l *Login) created(w http.ResponseWriter, r *http.Request) {
	page := "/#/github-ready"
	if err := l.saveGitHub(r); err != nil {
		slog.WarnContext(r.Context(), "setting up github", "error", err)
		page = "/#/github-failed"
	}
	http.Redirect(w, r, page, http.StatusSeeOther)
}

func (l *Login) saveGitHub(r *http.Request) error {
	l.mu.Lock()
	state, until := l.setupState, l.setupUntil
	ok := state != "" && time.Now().Before(until) && subtle.ConstantTimeCompare([]byte(state), []byte(r.URL.Query().Get("state"))) == 1
	if ok {
		l.setupState = "" // works once
	}
	l.mu.Unlock()
	if !ok {
		return errors.New("not a setup that the owner started")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var made struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
		Owner  struct {
			ID int64 `json:"id"`
		} `json:"owner"`
	}
	if err := call(ctx, "POST", l.urls.githubAPI+"/app-manifests/"+url.PathEscape(r.URL.Query().Get("code"))+"/conversions", "", nil, &made); err != nil {
		return err
	}
	if made.ID == "" || made.Secret == "" || made.Owner.ID <= 0 {
		return errors.New("github sent an incomplete app")
	}
	owner := strconv.FormatInt(made.Owner.ID, 10)
	if err := l.store.SaveSettings(ctx, map[string]string{"github_id": made.ID, "github_secret": made.Secret, "github_owner": owner}); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.github, l.githubUser = app{made.ID, made.Secret}, owner
	return nil
}

// publicHeader is what X-Dayline-Public says: how people sign in.
func (l *Login) publicHeader() string { return cmp.Or(strings.Join(l.ways(), " "), "link") }

// ---- storage

func (s *Store) Settings(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		out[name] = value
	}
	return out, rows.Err()
}

func (s *Store) SaveSettings(ctx context.Context, settings map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for name, value := range settings {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO settings (name, value) VALUES (?, ?)`, name, value); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) StartSession(ctx context.Context, hash string, person int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (hash, user_id) VALUES (?, ?)`, hash, person)
	return err
}

// AccountSession starts a session for whoever an outside account belongs to. If
// it's new here, an unused invitation connects it to the person invited.
func (s *Store) AccountSession(ctx context.Context, way, account, inviteHash, sessionHash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	var person int64
	err = tx.QueryRowContext(ctx, `SELECT user_id FROM accounts WHERE way = ? AND account = ?`, way, account).Scan(&person)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.QueryRowContext(ctx, `DELETE FROM links WHERE hash = ? AND expires > ? RETURNING user_id`, inviteHash, now).Scan(&person); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO accounts (way, account, user_id) VALUES (?, ?, ?)`, way, account, person)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET seen = ? WHERE id = ?`, now, person); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions (hash, user_id) VALUES (?, ?)`, sessionHash, person); err != nil {
		return err
	}
	return tx.Commit()
}
