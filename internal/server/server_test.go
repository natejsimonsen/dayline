package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/natejsimonsen/dayline/internal/ai"
	"github.com/natejsimonsen/dayline/internal/auth"
	"github.com/natejsimonsen/dayline/internal/feeds"
	"github.com/natejsimonsen/dayline/internal/store"
	"github.com/natejsimonsen/dayline/internal/viewer"
)

// site is a fake blog: an HTML home page that advertises a feed.
func site(t *testing.T) *httptest.Server {
	date := time.Now().Add(-time.Hour).Format(time.RFC1123Z)
	old := time.Now().AddDate(-1, 0, 0).Format(time.RFC1123Z)
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><head><link rel="alternate" type="application/rss+xml" href="posts.xml"></head><body><p>I sell blogs.</p></body></html>`)
	})
	mux.HandleFunc("/posts.xml", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<rss version="2.0"><channel><title>Blog &amp;amp; Co</title><link>https://example.com</link>
			<item><guid>1</guid><title>New post</title><link>https://example.com/1</link><pubDate>%s</pubDate>
			<description><![CDATA[<p>Hi</p><script>alert(1)</script><img src="x" onerror="alert(1)">]]></description></item>
			<item><guid>2</guid><title>Old post</title><link>javascript:alert(1)</link><pubDate>%s</pubDate></item>
			</channel></rss>`, date, old)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func me(t *testing.T) context.Context { return viewer.As(t.Context(), viewer.Owner) }

// paths remembers where each test's database is, for raw.
var paths = map[*store.Store]string{}

func setup(t *testing.T) (*store.Store, *feeds.Feeds) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	paths[db] = path
	t.Cleanup(func() { db.Close() })
	return db, feeds.New(db, true)
}

// raw opens the database directly, to look at or change what the store hides.
func raw(t *testing.T, path string) *sql.DB {
	conn, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func newServer(db *store.Store, fetch *feeds.Feeds, l *auth.Login) *Server {
	return &Server{Store: db, Feeds: fetch, AI: ai.New(db, fetch, "", ""), Nightly: ai.NewNightly(db, fetch, nil), Login: l}
}

func TestAddDiscoversSanitizesAndKeepsReadState(t *testing.T) {
	db, fetch := setup(t)
	res, err := fetch.Add(me(t), "some words, then "+site(t).URL+"/")
	if err != nil || len(res) != 1 || res[0].Error != "" || res[0].Title != "Blog & Co" || !res[0].New {
		t.Fatalf("add: %+v %v", res, err)
	}
	unread, err := db.Items(me(t), store.ItemQuery{View: "unread", Limit: 10})
	if err != nil || len(unread) != 1 || unread[0].Title != "New post" {
		t.Fatalf("only the recent post should be unread: %+v %v", unread, err)
	}
	it, err := db.Item(me(t), unread[0].ID)
	if err != nil || !strings.Contains(it.Content, "Hi") || strings.Contains(it.Content, "alert") {
		t.Fatalf("content not sanitized: %q %v", it.Content, err)
	}
	all, _ := db.Items(me(t), store.ItemQuery{Limit: 10})
	if len(all) != 2 || all[1].URL != "" {
		t.Fatalf("javascript: link should be dropped: %+v", all)
	}

	ids, err := db.MarkAllRead(me(t), 0, 999, 0)
	if err != nil || len(ids) != 1 {
		t.Fatalf("mark all: %v %v", ids, err)
	}
	if n := fetch.RefreshAll(me(t)); n != 0 {
		t.Fatalf("refresh re-added %d items", n)
	}
	if unread, _ = db.Items(me(t), store.ItemQuery{View: "unread", Limit: 10}); len(unread) != 0 {
		t.Fatal("refresh made read items unread")
	}
}

func TestPrivateAddressesAreRefused(t *testing.T) {
	db, _ := setup(t)
	res, _ := feeds.New(db, false).Add(me(t), site(t).URL)
	if len(res) != 1 || !strings.Contains(res[0].Error, "private network") {
		t.Fatalf("got %+v", res)
	}
}

func TestOPMLRoundTrip(t *testing.T) {
	_, fetch := setup(t)
	var buf bytes.Buffer
	feeds.WriteOPML(&buf, []store.Feed{{Title: "A & B", URL: site(t).URL + "/posts.xml"}})
	nested := strings.Replace(buf.String(), "<body>", `<body><outline text="Folder">`, 1)
	nested = strings.Replace(nested, "</body>", `</outline></body>`, 1)
	res, err := fetch.Add(me(t), nested)
	if err != nil || len(res) != 1 || res[0].Title != "A & B" || !res[0].New {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestPagingAndState(t *testing.T) {
	db, _ := setup(t)
	id, _, _ := db.AddFeed(me(t), "https://example.com/f", "F", "")
	now := time.Now().Unix()
	db.SaveItems(me(t), id, []store.Item{{GUID: "a", Title: "100% a", Published: now}, {GUID: "b", Title: "b", Published: now}, {GUID: "c", Title: "c", Published: now - 5}})
	var titles string
	var q = store.ItemQuery{Limit: 1}
	for range 3 {
		page, err := db.Items(me(t), q)
		if err != nil || len(page) != 1 {
			t.Fatal(page, err)
		}
		titles += page[0].Title + ","
		q.BeforeTime, q.BeforeID = page[0].Published, page[0].ID
	}
	if titles != "b,100% a,c," {
		t.Fatal(titles)
	}
	if found, _ := db.Items(me(t), store.ItemQuery{Search: "0%", Limit: 9}); len(found) != 1 {
		t.Fatal("search should match % literally", found)
	}
	if recent, _ := db.Items(me(t), store.ItemQuery{Since: now - 1, Limit: 9}); len(recent) != 2 {
		t.Fatal("since should leave out older items", recent)
	}
	yes := true
	db.SetState(me(t), []int64{1}, nil, &yes)
	if it, _ := db.Item(me(t), 1); !it.Saved || it.Read {
		t.Fatalf("%+v", it)
	}
	db.DeleteFeed(me(t), id)
	if left, _ := db.Items(me(t), store.ItemQuery{Limit: 9}); len(left) != 0 {
		t.Fatal("items should go with their feed")
	}
}

func TestAPI(t *testing.T) {
	db, fetch := setup(t)
	h := AsOwner(newServer(db, fetch, nil).Routes())
	do := func(method, path, body string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for i := 0; i < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := do("POST", "/api/feeds", site(t).URL, "Sec-Fetch-Site", "cross-site"); w.Code != 403 {
		t.Fatal("cross-site write allowed:", w.Code)
	}
	if w := do("POST", "/api/feeds", "nothing here"); w.Code != 422 {
		t.Fatal(w.Code)
	}
	if w := do("POST", "/api/feeds", site(t).URL); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	var list struct{ Items []store.Item }
	json.Unmarshal(do("GET", "/api/items?view=unread", "").Body.Bytes(), &list)
	if len(list.Items) != 1 {
		t.Fatalf("%+v", list)
	}
	if got := strings.TrimSpace(do("GET", "/api/stats", "").Body.String()); got != `{"feeds":1,"unread":1,"favorites":0}` {
		t.Fatal(got)
	}
	if w := do("GET", "/api/items/12345", ""); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := do("GET", "/sw.js", ""); w.Code != 200 || strings.Contains(w.Body.String(), "__VERSION__") {
		t.Fatal(w.Code)
	}
	if w := do("GET", "/", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Dayline") {
		t.Fatal(w.Code)
	}
}

func TestAI(t *testing.T) {
	db, fetch := setup(t)
	asked := 0
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{
			"content": `{"bio": "Sells blogs.", "ai_signs": ["Generic"], "human_signs": ["Funny"], "ai_likelihood": 80}`}})
	}))
	t.Cleanup(ollama.Close)
	model := ai.New(db, fetch, ollama.URL, "m")
	blog := site(t).URL
	id, _, _ := db.AddFeed(me(t), blog+"/posts.xml", "Blog", blog)
	now := time.Now().Unix()
	db.SaveItems(me(t), id, []store.Item{
		{GUID: "long", Content: strings.Repeat("word ", 200), Published: now},
		{GUID: "short", Content: "hi", Published: now},
		{GUID: "old", Content: strings.Repeat("word ", 200), Published: 1e9},
	})
	for itemID, want := range map[int64]int{1: 80, 2: -1, 3: 0} {
		it, _ := db.Item(me(t), itemID)
		if c, err := model.Check(me(t), it); err != nil || c.Score != want || len(c.Reasons) != 1 {
			t.Fatalf("item %d: %+v %v", itemID, c, err)
		}
	}
	it, _ := db.Item(me(t), 1)
	model.Check(me(t), it)
	if asked != 1 {
		t.Fatalf("asked the model %d times, want 1 (then cached)", asked)
	}
	for range 2 {
		if w, err := model.Writer(me(t), it); err != nil || w.Bio != "Sells blogs." || w.Source == "" {
			t.Fatalf("%+v %v", w, err)
		}
	}
	if asked != 2 {
		t.Fatalf("writer not cached: asked %d times", asked)
	}
}

func TestStrangersCanOnlyRead(t *testing.T) {
	db, fetch := setup(t)
	id, _, _ := db.AddFeed(me(t), "https://example.com/feed?key=SECRET", "F", "")
	db.SaveItems(me(t), id, []store.Item{{GUID: "a", Title: "a", Content: "x", Published: time.Now().Unix()}})
	yes := true
	db.SetState(me(t), []int64{1}, &yes, nil)
	door := FrontDoor(db, newServer(db, fetch, nil).Routes(), newServer(db, fetch, nil).PublicRoutes(), "")
	do := func(method, path string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(`{"ids":[1],"saved":true}`))
		for i := 0; i < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		door.ServeHTTP(w, r)
		return w
	}
	for _, try := range []string{"POST /api/feeds", "PATCH /api/feeds/1", "DELETE /api/feeds/1", "POST /api/items/state",
		"POST /api/read-all", "POST /api/refresh", "POST /api/items/1/full", "POST /api/items/1/writer", "POST /api/items/1/ai-check",
		"GET /api/stats", "POST /api/browser-error", "POST /api/nightly", "DELETE //api/feeds/1", "DELETE /api/../api/feeds/1"} {
		method, path, _ := strings.Cut(try, " ")
		if w := do(method, path); w.Code < 300 {
			t.Errorf("stranger could %s: %d", try, w.Code)
		}
	}
	if w := do("GET", "/feeds.opml"); w.Code != 404 {
		t.Error("stranger could download feed addresses")
	}
	if w := do("GET", "/metrics"); w.Code != 404 {
		t.Error("stranger could read metrics")
	}
	for _, path := range []string{"/", "/app.css", "/js/main.js", "/sw.js", "/api/feeds", "/api/items?view=unread", "/api/items/1"} {
		w := do("GET", path)
		body := w.Body.String()
		if w.Code != 200 || w.Header().Get("X-Dayline-Public") == "" || strings.Contains(body, "SECRET") || strings.Contains(body, `"read":true`) {
			t.Errorf("GET %s: %d %s", path, w.Code, body)
		}
	}
	if list, _ := db.Feeds(me(t)); len(list) != 1 {
		t.Fatal("a stranger deleted a feed")
	}
	me := []string{"Tailscale-User-Login", "me@example.com"}
	if w := do("POST", "/api/items/state", me...); w.Code != 200 {
		t.Error("owner locked out", w.Code)
	}
	if w := do("POST", "/api/items/state", append(me, "Tailscale-Funnel-Request", "?1")...); w.Code != 403 {
		t.Error("a Funnel request was trusted", w.Code)
	}
}

func TestMetrics(t *testing.T) {
	db, fetch := setup(t)
	db.AddFeed(me(t), "https://example.com/a?key=SECRET", "Same", "")
	db.AddFeed(me(t), "https://example.com/b", "Same", "") // equal titles must not break collection
	h := AsOwner(newServer(db, fetch, nil).Routes())
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	get("/api/items/12345")
	w := get("/metrics")
	for _, want := range []string{`dayline_feed_up{feed="Same",feed_id="2"} 1`, "dayline_database_bytes", "dayline_build_info",
		`http_route="/api/items/{id}",http_response_status_code="404"`} {
		body := strings.ReplaceAll(w.Body.String(), `http_request_method="GET",http_response_status_code="404",http_route="/api/items/{id}"`, `http_route="/api/items/{id}",http_response_status_code="404"`)
		if w.Code != 200 || !strings.Contains(body, want) {
			t.Errorf("%d, missing %s in\n%s", w.Code, want, body)
		}
	}
	if strings.Contains(w.Body.String(), "SECRET") {
		t.Error("feed address leaked")
	}
}

func TestNightlyLabels(t *testing.T) {
	db, fetch := setup(t)
	score, asked := 76, 0
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{
			"content": fmt.Sprintf(`{"ai_signs": ["a"], "human_signs": ["b"], "ai_likelihood": %d}`, score)}})
		score-- // the next article gets 75, which is not above 75
	}))
	t.Cleanup(ollama.Close)
	id, _, _ := db.AddFeed(me(t), "https://example.com/f", "F", "")
	now, long := time.Now().Unix(), strings.Repeat("word ", 200)
	db.SaveItems(me(t), id, []store.Item{
		{GUID: "newest", Content: long, Published: now}, {GUID: "next", Content: long, Published: now - 9},
		{GUID: "short", Content: "hi", Published: now - 10}, {GUID: "old", Content: long, Published: 1e9},
	})
	n := ai.NewNightly(db, fetch, ai.New(db, fetch, ollama.URL, "m"))
	n.Check(me(t), 0)
	n.Check(me(t), 0) // nothing left to ask about
	if asked != 2 {
		t.Fatalf("asked %d times, want 2", asked)
	}
	items, _ := db.Items(me(t), store.ItemQuery{Limit: 9})
	for i, want := range []bool{true, false, false, false} {
		if items[i].LooksAI != want {
			t.Errorf("item %d labeled %v", i, items[i].LooksAI)
		}
	}
	if it, _ := db.Item(me(t), 1); !it.LooksAI {
		t.Error("open article lost its label")
	}
	w := httptest.NewRecorder()
	newServer(db, fetch, nil).PublicRoutes().ServeHTTP(w, httptest.NewRequest("GET", "/api/items", nil))
	if strings.Contains(w.Body.String(), "looksAI") {
		t.Error("labels are public")
	}
}

func TestProgress(t *testing.T) {
	db, fetch := setup(t)
	id, _, _ := db.AddFeed(me(t), "https://example.com/f", "F", "")
	db.SaveItems(me(t), id, []store.Item{{GUID: "a", Published: time.Now().Unix()}})
	h := AsOwner(newServer(db, fetch, nil).Routes())
	save := func(body string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/api/items/state", strings.NewReader(body)))
		return w.Code
	}
	for _, body := range []string{
		`{"ids":[1],"progress":{"block":12.5,"percent":40,"at":2000}}`,
		`{"ids":[1],"progress":{"block":3,"percent":9,"at":1000}}`,  // older, so ignored
		`{"ids":[99],"progress":{"block":3,"percent":9,"at":1000}}`, // no such article
	} {
		if code := save(body); code != 200 {
			t.Fatal(code, body)
		}
	}
	it, _ := db.Item(me(t), 1)
	if it.Progress == nil || it.Progress.Block != 12.5 || it.Progress.Percent != 40 || it.Read {
		t.Fatalf("%+v %+v", it, it.Progress)
	}
	reading := func() int {
		items, err := db.Items(me(t), store.ItemQuery{View: "reading", Limit: 9})
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	if reading() != 1 {
		t.Error("a half-read article should be listed")
	}
	for _, path := range []string{"/api/items/1", "/api/items", "/api/items?view=reading"} {
		w := httptest.NewRecorder()
		newServer(db, fetch, nil).PublicRoutes().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || strings.Contains(w.Body.String(), "progress") {
			t.Error("progress is public at", path)
		}
	}
	save(`{"ids":[1],"progress":{"block":50,"percent":100,"at":3000}}`)
	if reading() != 0 {
		t.Error("a finished article should not be listed")
	}
}

func TestGroups(t *testing.T) {
	db, fetch := setup(t)
	answer := "design"
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"content": `{"group": "` + answer + `"}`}})
	}))
	t.Cleanup(ollama.Close)
	id, _, _ := db.AddFeed(me(t), "https://example.com/f", "F", "")
	db.SaveItems(me(t), id, []store.Item{{GUID: "a", Published: 2}, {GUID: "b", Published: 1}})
	n := ai.NewNightly(db, fetch, ai.New(db, fetch, ollama.URL, "m"))
	n.SortIntoGroups(me(t), 1) // only the newest
	answer = "made-up"
	n.SortIntoGroups(me(t), 0)
	items, err := db.Items(me(t), store.ItemQuery{Group: "design", Limit: 9})
	if err != nil || len(items) != 1 || items[0].Group != "design" {
		t.Fatalf("%+v %v", items, err)
	}
	if left, _ := db.Ungrouped(me(t), ai.GroupIDs()); len(left) != 1 {
		t.Fatal("a made-up group was accepted", left)
	}
	db.SetGroup(me(t), 1, "retired") // no longer in the list
	if left, _ := db.Ungrouped(me(t), ai.GroupIDs()); len(left) != 2 {
		t.Fatal("an article in a removed group should be sorted again", left)
	}
}

func TestReadView(t *testing.T) {
	db, _ := setup(t)
	id, _, _ := db.AddFeed(me(t), "https://example.com/f", "F", "")
	now := time.Now().Unix()
	db.SaveItems(me(t), id, []store.Item{{GUID: "a", Published: now}, {GUID: "b", Published: now}, {GUID: "c", Published: now}})
	yes, no := true, false
	db.SetState(me(t), []int64{1}, &yes, nil)
	db.MarkAllRead(me(t), 0, 99, 0) // not the same as reading them
	read := func() (ids []int64) {
		items, _ := db.Items(me(t), store.ItemQuery{View: "read", Limit: 9})
		for _, it := range items {
			ids = append(ids, it.ID)
		}
		return ids
	}
	if got := fmt.Sprint(read()); got != "[1]" {
		t.Fatal(got)
	}
	db.SetState(me(t), []int64{2}, &yes, nil)
	db.SetState(me(t), []int64{1}, &no, nil)
	db.SetState(me(t), []int64{2}, nil, &yes) // liking doesn't change it
	if got := fmt.Sprint(read()); got != "[2]" {
		t.Fatal(got)
	}
}

func TestFriends(t *testing.T) {
	db, fetch := setup(t)
	door := FrontDoor(db, newServer(db, fetch, nil).Routes(), newServer(db, fetch, nil).PublicRoutes(), "me@example.com")
	do := func(method, path, body string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for i := 0; i < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		door.ServeHTTP(w, r)
		return w
	}
	owner := []string{"Tailscale-User-Login", "Me@Example.com"}
	must := func(w *httptest.ResponseRecorder, want int, what string) *httptest.ResponseRecorder {
		t.Helper()
		if w.Code != want {
			t.Fatalf("%s: %d %s", what, w.Code, w.Body)
		}
		return w
	}

	// Someone else on the tailnet is not the owner.
	must(do("POST", "/api/people", `{"name":"X"}`, "Tailscale-User-Login", "guest@example.com"), 403, "tailnet guest inviting")
	must(do("POST", "/api/people", `{"name":"X"}`), 403, "stranger inviting")

	invite := func() string {
		var out struct{ Token string }
		json.Unmarshal(must(do("POST", "/api/people", `{"name":"Sam"}`, owner...), 200, "inviting").Body.Bytes(), &out)
		return out.Token
	}
	token := invite()
	must(do("POST", "/api/join", `{"token":"wrong"}`), 422, "made-up invitation")
	must(do("POST", "/api/join", `{"token":"`+token+`"}`, "Sec-Fetch-Site", "cross-site"), 403, "joining from another site")
	joined := must(do("POST", "/api/join", `{"token":"`+token+`","name":" Samantha "}`), 200, "joining")
	must(do("POST", "/api/join", `{"token":"`+token+`"}`), 422, "reusing an invitation")
	c := joined.Result().Cookies()[0]
	if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("weak cookie: %+v", c)
	}
	sam := []string{"Cookie", c.Name + "=" + c.Value}
	var hashed string
	raw(t, paths[db]).QueryRow(`SELECT hash FROM sessions`).Scan(&hashed)
	if hashed == c.Value {
		t.Fatal("the session is stored unhashed")
	}

	// Forged cookies are strangers.
	for _, bad := range []string{"x", hashed, ""} {
		must(do("GET", "/api/me", "", "Cookie", c.Name+"="+bad), 403, "forged cookie")
	}

	// The owner's feed, and one of Sam's.
	if w := must(do("POST", "/api/feeds", site(t).URL, owner...), 200, "owner adding"); !strings.Contains(w.Body.String(), `"new":true`) {
		t.Fatal(w.Body)
	}
	must(do("POST", "/api/feeds", site(t).URL+"/posts.xml?key=SECRET", sam...), 200, "friend adding")

	// What friends can't do.
	for _, try := range []string{"POST /api/people", "POST /api/people/2/link", "DELETE /api/people/2", "POST /api/refresh", "POST /api/nightly", "POST /api/groups",
		"POST /api/items/1/writer", "POST /api/items/1/ai-check", "GET /api/stats", "GET /metrics"} {
		method, path, _ := strings.Cut(try, " ")
		must(do(method, path, `{"name":"x"}`, sam...), 403, "friend doing "+try)
	}
	must(do("GET", "/api/people/2/feeds", "", owner...), 200, "owner seeing a friend's feeds")
	must(do("GET", "/api/people/1/feeds", "", sam...), 200, "friend seeing the owner's feeds")
	must(do("GET", "/api/people/3/feeds", "", sam...), 404, "friend seeing another friend's feeds")

	// Each person has their own feeds and their own state.
	var mine, theirs struct{ Items []store.Item }
	json.Unmarshal(do("GET", "/api/items", "", owner...).Body.Bytes(), &mine)
	json.Unmarshal(do("GET", "/api/items", "", sam...).Body.Bytes(), &theirs)
	if len(mine.Items) != 2 || len(theirs.Items) != 2 || mine.Items[0].ID == theirs.Items[0].ID {
		t.Fatalf("%+v %+v", mine, theirs)
	}
	ownersItem, samsItem := mine.Items[0].ID, theirs.Items[0].ID
	must(do("GET", fmt.Sprint("/api/items/", ownersItem), "", sam...), 404, "friend opening an article they don't follow")
	must(do("POST", fmt.Sprint("/api/items/", ownersItem, "/comments"), `{"text":"hi"}`, sam...), 404, "commenting on an article they can't see")

	// The owner follows one of Sam's feeds, without learning its address.
	must(do("POST", "/api/people/2/feeds/2", "", owner...), 200, "adding a friend's feed")
	must(do("POST", "/api/people/2/feeds/1", "", owner...), 404, "adding a feed they don't have")
	if w := do("GET", "/api/feeds", "", owner...); !strings.Contains(w.Body.String(), `"id":2`) || strings.Contains(w.Body.String(), "SECRET") {
		t.Fatal(w.Body)
	}
	if w := do("GET", "/feeds.opml", "", owner...); strings.Contains(w.Body.String(), "SECRET") {
		t.Fatal("address leaked in OPML")
	}
	body := fmt.Sprintf(`{"ids":[%d],"read":true,"saved":true}`, samsItem)
	must(do("POST", "/api/items/state", body, sam...), 200, "friend reading")
	if w := do("GET", fmt.Sprint("/api/items/", samsItem), "", owner...); strings.Contains(w.Body.String(), `"read":true`) || strings.Contains(w.Body.String(), `"saved":true`) {
		t.Fatal("state shared between people", w.Body)
	}

	// Comments, highlights and replies.
	comments := fmt.Sprint("/api/items/", samsItem, "/comments")
	var first store.Comment
	json.Unmarshal(must(do("POST", comments, `{"text":"<b>look</b>","quote":"  New\n post ","block":2}`, sam...), 200, "commenting").Body.Bytes(), &first)
	if first.Quote != "New post" || first.Block != 2 || first.Name != "Samantha" || first.ParentID != 0 {
		t.Fatalf("%+v", first)
	}
	must(do("POST", comments, `{"text":"  "}`, sam...), 422, "saying nothing")
	must(do("POST", comments, `{"text":"x","quote":"`+strings.Repeat("y", 1001)+`"}`, sam...), 422, "highlighting a whole book")
	must(do("POST", comments, `{"text":"x","parentId":999}`, sam...), 404, "replying to nothing")
	must(do("POST", "/api/threads/0", `{"text":"hello"}`, sam...), 404, "chatting, which is gone")
	var inbox store.Inbox
	check := func(who []string) {
		inbox = store.Inbox{}
		json.Unmarshal(must(do("GET", "/api/inbox", "", who...), 200, "inbox").Body.Bytes(), &inbox)
	}
	if check(owner); inbox.Unread != 1 || len(inbox.Entries) != 1 || inbox.Entries[0].ItemID != samsItem || inbox.Entries[0].Text != "<b>look</b>" || inbox.Entries[0].ToMe {
		t.Fatalf("%+v", inbox)
	}
	if check(sam); inbox.Unread != 0 || len(inbox.Entries) != 0 {
		t.Fatal("your own comments shouldn't be in your inbox", inbox)
	}
	var reply store.Comment
	json.Unmarshal(must(do("POST", comments, fmt.Sprintf(`{"text":"hi Sam","parentId":%d}`, first.ID), owner...), 200, "replying").Body.Bytes(), &reply)
	var nested store.Comment // a reply to a reply joins the thread
	json.Unmarshal(must(do("POST", comments, fmt.Sprintf(`{"text":"hey","parentId":%d}`, reply.ID), sam...), 200, "replying").Body.Bytes(), &nested)
	if reply.ParentID != first.ID || nested.ParentID != first.ID {
		t.Fatal(reply, nested)
	}
	if check(sam); inbox.Unread != 1 || !inbox.Entries[0].ToMe || !inbox.Entries[0].Unread {
		t.Fatalf("a reply should reach you: %+v", inbox)
	}
	must(do("POST", "/api/inbox/seen", "{}", sam...), 200, "marking all read")
	if check(sam); inbox.Unread != 0 || inbox.Entries[0].Unread {
		t.Fatalf("%+v", inbox)
	}
	if check(owner); inbox.Unread != 2 {
		t.Fatalf("%+v", inbox)
	}
	must(do("GET", comments, "", owner...), 200, "reading the comments")
	if check(owner); inbox.Unread != 0 {
		t.Fatal("reading comments should mark them seen", inbox)
	}
	must(do("DELETE", fmt.Sprint("/api/comments/", reply.ID), "", sam...), 404, "deleting someone else's comment")
	var list []store.Comment
	json.Unmarshal(do("GET", comments, "", sam...).Body.Bytes(), &list)
	if len(list) != 3 {
		t.Fatal("a friend deleted the owner's comment", list)
	}

	// Strangers see none of it.
	for _, path := range []string{"/api/inbox", comments, "/api/me", "/api/people/1/feeds"} {
		must(do("GET", path, ""), 403, "stranger opening "+path)
	}

	// A conversation keeps its article alive, and open to everyone in it.
	must(do("DELETE", "/api/feeds/2", "", sam...), 200, "unfollowing")
	must(do("DELETE", "/api/feeds/2", "", owner...), 200, "unfollowing")
	must(do("GET", fmt.Sprint("/api/items/", samsItem), "", owner...), 200, "opening an article people talked about")
	must(do("GET", fmt.Sprint("/api/items/", samsItem), ""), 404, "stranger opening an article people talked about")

	// Removing someone signs them out.
	must(do("DELETE", "/api/people/1", "", owner...), 404, "removing the owner")
	must(do("DELETE", "/api/people/2", "", owner...), 200, "removing a friend")
	must(do("GET", "/api/me", "", sam...), 403, "removed friend coming back")

	// Invitations expire.
	late := invite()
	raw(t, paths[db]).Exec(`UPDATE links SET expires = 1`)
	must(do("POST", "/api/join", `{"token":"`+late+`"}`), 422, "expired invitation")
	if _, err := db.SessionUser(t.Context(), "nope"); err != sql.ErrNoRows {
		t.Fatal(err)
	}
}

func TestFriendLimits(t *testing.T) {
	db, fetch := setup(t)
	sam, _ := db.AddPerson(me(t), "Sam")
	if _, err := fetch.Add(viewer.As(t.Context(), sam), strings.Repeat("a.example ", 1)+strings.Join(func() (l []string) {
		for i := range feeds.FriendFeeds + 1 {
			l = append(l, fmt.Sprintf("a%d.example", i))
		}
		return
	}(), " ")); err == nil || !strings.Contains(err.Error(), "up to") {
		t.Fatal("a friend can add endless feeds", err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r = r.WithContext(viewer.As(r.Context(), sam))
	var err error
	for range 7 {
		err = slowDown(r, "test", 5)
	}
	if err == nil {
		t.Fatal("friends aren't slowed down")
	}
}

func TestLogin(t *testing.T) {
	for _, way := range []string{"google", "github"} {
		t.Run(way, func(t *testing.T) { testLogin(t, way) })
	}
}

func testLogin(t *testing.T, way string) {
	db, fetch := setup(t)
	claims := map[string]any{} // what Google says
	githubID := 7              // what GitHub says
	githubToken := "tok"
	var sent url.Values
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		switch r.URL.Path {
		case "/google":
			sent = r.PostForm
			body, _ := json.Marshal(claims)
			json.NewEncoder(w).Encode(map[string]string{"id_token": "x." + base64.RawURLEncoding.EncodeToString(body) + ".x"})
		case "/github":
			sent = r.PostForm
			json.NewEncoder(w).Encode(map[string]string{"access_token": githubToken})
		case "/user":
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(401)
			}
			json.NewEncoder(w).Encode(map[string]int{"id": githubID})
		case "/app-manifests/new/conversions":
			fmt.Fprint(w, `{"client_id": "client", "client_secret": "shh", "owner": {"id": 42}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(fake.Close)
	cfg := auth.Config{Address: "https://me.example", OwnerEmail: "owner@example.com", Endpoints: &auth.Endpoints{
		GoogleAuth: "https://there.example/google", GoogleToken: fake.URL + "/google", GitHubAuth: "https://there.example/github",
		GitHubToken: fake.URL + "/github", GitHubAPI: fake.URL, GitHubNew: "https://there.example/new"}}
	l, err := auth.NewLogin(t.Context(), db, cfg)
	if err != nil {
		t.Fatal(err)
	}
	door := FrontDoor(db, newServer(db, fetch, l).Routes(), newServer(db, fetch, l).PublicRoutes(), "owner@example.com")
	owner := &http.Cookie{}
	get := func(path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		for _, c := range cookies {
			if c == owner {
				r.Header.Set("Tailscale-User-Login", "owner@example.com")
			} else {
				r.AddCookie(c)
			}
		}
		w := httptest.NewRecorder()
		door.ServeHTTP(w, r)
		return w
	}

	// Before it's set up, there's no way in here.
	if to := get("/auth/" + way).Header().Get("Location"); to != "/#/sign-in-failed" {
		t.Fatal(to)
	}
	if way == "google" {
		cfg.GoogleClientID, cfg.GoogleSecret = "client", "shh"
		l, _ = auth.NewLogin(t.Context(), db, cfg)
		door = FrontDoor(db, newServer(db, fetch, l).Routes(), newServer(db, fetch, l).PublicRoutes(), "owner@example.com")
	} else {
		if w := get("/setup/github"); w.Code != 404 {
			t.Fatal("a stranger could set up GitHub", w.Code)
		}
		if to := get("/auth/github/created?code=new&state=").Header().Get("Location"); to != "/#/github-failed" {
			t.Fatal("a stranger could install their own GitHub app", to)
		}
		page := get("/setup/github", owner).Body.String()
		_, after, _ := strings.Cut(page, "?state=")
		state, _, _ := strings.Cut(after, `"`)
		if len(state) != 43 || !strings.Contains(page, "https://me.example/auth/github/callback") {
			t.Fatal(page)
		}
		if to := get("/auth/github/created?code=new&state=wrong").Header().Get("Location"); to != "/#/github-failed" {
			t.Fatal("wrong state accepted", to)
		}
		if to := get("/auth/github/created?code=new&state=" + state).Header().Get("Location"); to != "/#/github-ready" {
			t.Fatal("setup failed", to)
		}
		if to := get("/auth/github/created?code=new&state=" + state).Header().Get("Location"); to != "/#/github-failed" {
			t.Fatal("setup state worked twice", to)
		}
		again, err := auth.NewLogin(t.Context(), db, cfg) // it's remembered
		if err != nil || fmt.Sprint(again.Ways()) != "[github]" {
			t.Fatal(again.Ways(), err)
		}
	}

	// trip goes there and back, and returns where it ended up and any session.
	trip := func(invite string, change func(back url.Values)) (string, *http.Cookie) {
		t.Helper()
		w := get("/auth/" + way + "?invite=" + invite)
		to, _ := url.Parse(w.Header().Get("Location"))
		if to.Host != "there.example" || to.Query().Get("redirect_uri") != "https://me.example/auth/"+way+"/callback" {
			t.Fatal("sent to", to)
		}
		clear(claims)
		for k, v := range map[string]any{"iss": "https://accounts.google.com", "aud": "client", "exp": time.Now().Add(time.Hour).Unix(),
			"nonce": to.Query().Get("nonce"), "sub": "sam", "email": "sam@example.com", "email_verified": true} {
			claims[k] = v
		}
		githubID, githubToken = 7, "tok"
		back := url.Values{"state": {to.Query().Get("state")}, "code": {"abc"}}
		if change != nil {
			change(back)
		}
		done := get("/auth/"+way+"/callback?"+back.Encode(), w.Result().Cookies()...)
		for _, c := range done.Result().Cookies() {
			if c.Name == "__Host-dayline" && c.MaxAge > 0 {
				return done.Header().Get("Location"), c
			}
		}
		return done.Header().Get("Location"), nil
	}
	who := func(c *http.Cookie) (me struct {
		ID    int64
		Owner bool
	}) {
		json.Unmarshal(get("/api/me", c).Body.Bytes(), &me)
		return me
	}

	if to, c := trip("", nil); to != "/#/not-invited" || c != nil {
		t.Fatal("got in without an invitation", to)
	}
	if to, c := trip("made-up", nil); to != "/#/not-invited" || c != nil {
		t.Fatal("got in with a made-up invitation", to)
	}
	sam, _ := db.AddPerson(me(t), "Sam")
	out, _ := newLink(me(t), db, sam)
	invite := out.(map[string]string)["token"]

	bad := map[string]func(url.Values){
		"wrong state": func(b url.Values) { b.Set("state", "x") },
		"no state":    func(b url.Values) { b.Del("state") },
		"cancelled":   func(b url.Values) { b.Del("code") },
	}
	if way == "google" {
		bad["another site's"] = func(url.Values) { claims["aud"] = "other" }
		bad["not google's"] = func(url.Values) { claims["iss"] = "https://evil.example" }
		bad["expired"] = func(url.Values) { claims["exp"] = 1 }
		bad["replayed"] = func(url.Values) { claims["nonce"] = "old" }
		bad["nobody's"] = func(url.Values) { claims["sub"] = "" }
	} else {
		bad["refused"] = func(url.Values) { githubToken = "" }
		bad["wrong token"] = func(url.Values) { githubToken = "nope" }
		bad["nobody's"] = func(url.Values) { githubID = 0 }
	}
	for name, change := range bad {
		if to, c := trip(invite, change); to != "/#/sign-in-failed" || c != nil {
			t.Errorf("%s identity accepted: %s", name, to)
		}
	}

	to, c := trip(invite, nil)
	if to != "/#/signed-in" || c == nil || who(c).ID != sam || who(c).Owner {
		t.Fatal("invited friend couldn't get in", to, c)
	}
	if sent.Get("client_secret") != "shh" || sent.Get("code_verifier") == "" {
		t.Fatal(sent)
	}
	if to, c := trip("", nil); to != "/#/signed-in" || who(c).ID != sam { // a second device
		t.Fatal("friend couldn't come back", to)
	}
	if to, c := trip(invite, func(url.Values) { claims["sub"], githubID = "eve", 8 }); to != "/#/not-invited" || c != nil {
		t.Fatal("invitation used twice", to)
	}

	// The owner's own account.
	if _, c := trip("", func(url.Values) {
		claims["sub"], claims["email"], claims["email_verified"] = "me", "Owner@example.com", false
		githubID = 43
	}); c != nil {
		t.Fatal("someone else became the owner")
	}
	if _, c := trip("", func(url.Values) { claims["sub"], claims["email"], githubID = "me", "Owner@example.com", 42 }); c == nil || !who(c).Owner {
		t.Fatal("owner couldn't get in")
	}

	// Invitations alone no longer work.
	r := httptest.NewRequest("POST", "/api/join", strings.NewReader(`{"token":"x"}`))
	w := httptest.NewRecorder()
	if door.ServeHTTP(w, r); w.Code != 403 {
		t.Fatal(w.Code)
	}
	db.RemovePerson(me(t), sam)
	if to, c := trip("", nil); to != "/#/not-invited" || c != nil {
		t.Fatal("removed friend got back in", to)
	}
}
