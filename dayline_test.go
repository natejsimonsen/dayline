package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func me(t *testing.T) context.Context { return as(t.Context(), ownerID) }

func setup(t *testing.T) (*Store, *Feeds) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store, NewFeeds(store, true)
}

func TestAddDiscoversSanitizesAndKeepsReadState(t *testing.T) {
	store, feeds := setup(t)
	res, err := feeds.Add(me(t), "some words, then "+site(t).URL+"/")
	if err != nil || len(res) != 1 || res[0].Error != "" || res[0].Title != "Blog & Co" || !res[0].New {
		t.Fatalf("add: %+v %v", res, err)
	}
	unread, err := store.Items(me(t), ItemQuery{View: "unread", Limit: 10})
	if err != nil || len(unread) != 1 || unread[0].Title != "New post" {
		t.Fatalf("only the recent post should be unread: %+v %v", unread, err)
	}
	it, err := store.Item(me(t), unread[0].ID)
	if err != nil || !strings.Contains(it.Content, "Hi") || strings.Contains(it.Content, "alert") {
		t.Fatalf("content not sanitized: %q %v", it.Content, err)
	}
	all, _ := store.Items(me(t), ItemQuery{Limit: 10})
	if len(all) != 2 || all[1].URL != "" {
		t.Fatalf("javascript: link should be dropped: %+v", all)
	}

	ids, err := store.MarkAllRead(me(t), 0, 999, 0)
	if err != nil || len(ids) != 1 {
		t.Fatalf("mark all: %v %v", ids, err)
	}
	if n := feeds.RefreshAll(me(t)); n != 0 {
		t.Fatalf("refresh re-added %d items", n)
	}
	if unread, _ = store.Items(me(t), ItemQuery{View: "unread", Limit: 10}); len(unread) != 0 {
		t.Fatal("refresh made read items unread")
	}
}

func TestPrivateAddressesAreRefused(t *testing.T) {
	store, _ := setup(t)
	res, _ := NewFeeds(store, false).Add(me(t), site(t).URL)
	if len(res) != 1 || !strings.Contains(res[0].Error, "private network") {
		t.Fatalf("got %+v", res)
	}
}

func TestOPMLRoundTrip(t *testing.T) {
	_, feeds := setup(t)
	var buf bytes.Buffer
	writeOPML(&buf, []Feed{{Title: "A & B", URL: site(t).URL + "/posts.xml"}})
	nested := strings.Replace(buf.String(), "<body>", `<body><outline text="Folder">`, 1)
	nested = strings.Replace(nested, "</body>", `</outline></body>`, 1)
	res, err := feeds.Add(me(t), nested)
	if err != nil || len(res) != 1 || res[0].Title != "A & B" || !res[0].New {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestPagingAndState(t *testing.T) {
	store, _ := setup(t)
	id, _, _ := store.AddFeed(me(t), "https://example.com/f", "F", "")
	now := time.Now().Unix()
	store.SaveItems(me(t), id, []Item{{GUID: "a", Title: "100% a", Published: now}, {GUID: "b", Title: "b", Published: now}, {GUID: "c", Title: "c", Published: now - 5}})
	var titles string
	var q = ItemQuery{Limit: 1}
	for range 3 {
		page, err := store.Items(me(t), q)
		if err != nil || len(page) != 1 {
			t.Fatal(page, err)
		}
		titles += page[0].Title + ","
		q.BeforeTime, q.BeforeID = page[0].Published, page[0].ID
	}
	if titles != "b,100% a,c," {
		t.Fatal(titles)
	}
	if found, _ := store.Items(me(t), ItemQuery{Search: "0%", Limit: 9}); len(found) != 1 {
		t.Fatal("search should match % literally", found)
	}
	if recent, _ := store.Items(me(t), ItemQuery{Since: now - 1, Limit: 9}); len(recent) != 2 {
		t.Fatal("since should leave out older items", recent)
	}
	yes := true
	store.SetState(me(t), []int64{1}, nil, &yes)
	if it, _ := store.Item(me(t), 1); !it.Saved || it.Read {
		t.Fatalf("%+v", it)
	}
	store.DeleteFeed(me(t), id)
	if left, _ := store.Items(me(t), ItemQuery{Limit: 9}); len(left) != 0 {
		t.Fatal("items should go with their feed")
	}
}

func TestAPI(t *testing.T) {
	store, feeds := setup(t)
	h := AsOwner(Routes(store, feeds, NewAI(store, feeds, "", ""), &Nightly{}))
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
	var list struct{ Items []Item }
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
	store, feeds := setup(t)
	asked := 0
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{
			"content": `{"bio": "Sells blogs.", "ai_signs": ["Generic"], "human_signs": ["Funny"], "ai_likelihood": 80}`}})
	}))
	t.Cleanup(ollama.Close)
	ai := NewAI(store, feeds, ollama.URL, "m")
	blog := site(t).URL
	id, _, _ := store.AddFeed(me(t), blog+"/posts.xml", "Blog", blog)
	now := time.Now().Unix()
	store.SaveItems(me(t), id, []Item{
		{GUID: "long", Content: strings.Repeat("word ", 200), Published: now},
		{GUID: "short", Content: "hi", Published: now},
		{GUID: "old", Content: strings.Repeat("word ", 200), Published: 1e9},
	})
	for itemID, want := range map[int64]int{1: 80, 2: -1, 3: 0} {
		it, _ := store.Item(me(t), itemID)
		if c, err := ai.Check(me(t), it); err != nil || c.Score != want || len(c.Reasons) != 1 {
			t.Fatalf("item %d: %+v %v", itemID, c, err)
		}
	}
	it, _ := store.Item(me(t), 1)
	ai.Check(me(t), it)
	if asked != 1 {
		t.Fatalf("asked the model %d times, want 1 (then cached)", asked)
	}
	for range 2 {
		if w, err := ai.Writer(me(t), it); err != nil || w.Bio != "Sells blogs." || w.Source == "" {
			t.Fatalf("%+v %v", w, err)
		}
	}
	if asked != 2 {
		t.Fatalf("writer not cached: asked %d times", asked)
	}
}

func TestStrangersCanOnlyRead(t *testing.T) {
	store, feeds := setup(t)
	id, _, _ := store.AddFeed(me(t), "https://example.com/feed?key=SECRET", "F", "")
	store.SaveItems(me(t), id, []Item{{GUID: "a", Title: "a", Content: "x", Published: time.Now().Unix()}})
	yes := true
	store.SetState(me(t), []int64{1}, &yes, nil)
	door := FrontDoor(store, Routes(store, feeds, NewAI(store, feeds, "", ""), &Nightly{}), PublicRoutes(store), "")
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
	for _, path := range []string{"/", "/app.js", "/sw.js", "/api/feeds", "/api/items?view=unread", "/api/items/1"} {
		w := do("GET", path)
		body := w.Body.String()
		if w.Code != 200 || w.Header().Get("X-Dayline-Public") == "" || strings.Contains(body, "SECRET") || strings.Contains(body, `"read":true`) {
			t.Errorf("GET %s: %d %s", path, w.Code, body)
		}
	}
	if feeds, _ := store.Feeds(me(t)); len(feeds) != 1 {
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
	store, feeds := setup(t)
	store.AddFeed(me(t), "https://example.com/a?key=SECRET", "Same", "")
	store.AddFeed(me(t), "https://example.com/b", "Same", "") // equal titles must not break collection
	h := AsOwner(Routes(store, feeds, NewAI(store, feeds, "", ""), &Nightly{}))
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
	store, feeds := setup(t)
	score, asked := 76, 0
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{
			"content": fmt.Sprintf(`{"ai_signs": ["a"], "human_signs": ["b"], "ai_likelihood": %d}`, score)}})
		score-- // the next article gets 75, which is not above 75
	}))
	t.Cleanup(ollama.Close)
	id, _, _ := store.AddFeed(me(t), "https://example.com/f", "F", "")
	now, long := time.Now().Unix(), strings.Repeat("word ", 200)
	store.SaveItems(me(t), id, []Item{
		{GUID: "newest", Content: long, Published: now}, {GUID: "next", Content: long, Published: now - 9},
		{GUID: "short", Content: "hi", Published: now - 10}, {GUID: "old", Content: long, Published: 1e9},
	})
	n := &Nightly{store: store, feeds: feeds, ai: NewAI(store, feeds, ollama.URL, "m")}
	n.Check(me(t), 0)
	n.Check(me(t), 0) // nothing left to ask about
	if asked != 2 {
		t.Fatalf("asked %d times, want 2", asked)
	}
	items, _ := store.Items(me(t), ItemQuery{Limit: 9})
	for i, want := range []bool{true, false, false, false} {
		if items[i].LooksAI != want {
			t.Errorf("item %d labeled %v", i, items[i].LooksAI)
		}
	}
	if it, _ := store.Item(me(t), 1); !it.LooksAI {
		t.Error("open article lost its label")
	}
	w := httptest.NewRecorder()
	PublicRoutes(store).ServeHTTP(w, httptest.NewRequest("GET", "/api/items", nil))
	if strings.Contains(w.Body.String(), "looksAI") {
		t.Error("labels are public")
	}
}

func TestProgress(t *testing.T) {
	store, feeds := setup(t)
	id, _, _ := store.AddFeed(me(t), "https://example.com/f", "F", "")
	store.SaveItems(me(t), id, []Item{{GUID: "a", Published: time.Now().Unix()}})
	h := AsOwner(Routes(store, feeds, NewAI(store, feeds, "", ""), &Nightly{}))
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
	it, _ := store.Item(me(t), 1)
	if it.Progress == nil || it.Progress.Block != 12.5 || it.Progress.Percent != 40 || it.Read {
		t.Fatalf("%+v %+v", it, it.Progress)
	}
	reading := func() int {
		items, err := store.Items(me(t), ItemQuery{View: "reading", Limit: 9})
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
		PublicRoutes(store).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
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
	store, feeds := setup(t)
	answer := "design"
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"content": `{"group": "` + answer + `"}`}})
	}))
	t.Cleanup(ollama.Close)
	id, _, _ := store.AddFeed(me(t), "https://example.com/f", "F", "")
	store.SaveItems(me(t), id, []Item{{GUID: "a", Published: 2}, {GUID: "b", Published: 1}})
	n := &Nightly{store: store, feeds: feeds, ai: NewAI(store, feeds, ollama.URL, "m")}
	n.SortIntoGroups(me(t), 1) // only the newest
	answer = "made-up"
	n.SortIntoGroups(me(t), 0)
	items, err := store.Items(me(t), ItemQuery{Group: "design", Limit: 9})
	if err != nil || len(items) != 1 || items[0].Group != "design" {
		t.Fatalf("%+v %v", items, err)
	}
	if left, _ := store.Ungrouped(me(t)); len(left) != 1 {
		t.Fatal("a made-up group was accepted", left)
	}
	store.SetGroup(me(t), 1, "retired") // no longer in the list
	if left, _ := store.Ungrouped(me(t)); len(left) != 2 {
		t.Fatal("an article in a removed group should be sorted again", left)
	}
}

func TestUpgradeKeepsYourData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	for _, q := range []string{ // put it back how it was before there were people
		`DELETE FROM users`, `PRAGMA user_version = 0`,
		`INSERT INTO feeds (id, url, title) VALUES (1, 'https://example.com/f', 'F')`,
		fmt.Sprintf(`INSERT INTO items (id, feed_id, guid, title, published, read, saved) VALUES
			(1, 1, 'a', 'read and liked', %d, 1, 1), (2, 1, 'b', 'unread', %d, 0, 0), (3, 1, 'c', 'old', 1000001, 1, 0), (4, 1, 'd', 'old but unread', 1000001, 0, 0)`, now, now-5),
		`INSERT INTO progress VALUES (1, 12.5, 40, 5000)`,
	} {
		if _, err := store.db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	store.Close()
	for range 2 { // the second time, there must be nothing left to do
		if store, err = OpenStore(path); err != nil {
			t.Fatal(err)
		}
		defer store.Close()
	}
	count := func(view string) int {
		items, err := store.Items(me(t), ItemQuery{View: view, Limit: 9})
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	if count("unread") != 2 || count("saved") != 1 || count("all") != 4 || count("read") != 1 || count("reading") != 1 {
		t.Fatal(count("unread"), count("saved"), count("all"), count("read"), count("reading"))
	}
	if it, _ := store.Item(me(t), 1); it.Progress == nil || it.Progress.Percent != 40 || !it.Read || !it.Saved {
		t.Fatalf("%+v", it)
	}
}

func TestReadView(t *testing.T) {
	store, _ := setup(t)
	id, _, _ := store.AddFeed(me(t), "https://example.com/f", "F", "")
	now := time.Now().Unix()
	store.SaveItems(me(t), id, []Item{{GUID: "a", Published: now}, {GUID: "b", Published: now}, {GUID: "c", Published: now}})
	yes, no := true, false
	store.SetState(me(t), []int64{1}, &yes, nil)
	store.MarkAllRead(me(t), 0, 99, 0) // not the same as reading them
	read := func() (ids []int64) {
		items, _ := store.Items(me(t), ItemQuery{View: "read", Limit: 9})
		for _, it := range items {
			ids = append(ids, it.ID)
		}
		return ids
	}
	if got := fmt.Sprint(read()); got != "[1]" {
		t.Fatal(got)
	}
	store.SetState(me(t), []int64{2}, &yes, nil)
	store.SetState(me(t), []int64{1}, &no, nil)
	store.SetState(me(t), []int64{2}, nil, &yes) // liking doesn't change it
	if got := fmt.Sprint(read()); got != "[2]" {
		t.Fatal(got)
	}
}

func TestFriends(t *testing.T) {
	store, feeds := setup(t)
	door := FrontDoor(store, Routes(store, feeds, NewAI(store, feeds, "", ""), &Nightly{}), PublicRoutes(store), "me@example.com")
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
	var raw string
	store.db.QueryRow(`SELECT hash FROM sessions`).Scan(&raw)
	if raw == c.Value {
		t.Fatal("the session is stored unhashed")
	}

	// Forged cookies are strangers.
	for _, bad := range []string{"x", raw, ""} {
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
	var mine, theirs struct{ Items []Item }
	json.Unmarshal(do("GET", "/api/items", "", owner...).Body.Bytes(), &mine)
	json.Unmarshal(do("GET", "/api/items", "", sam...).Body.Bytes(), &theirs)
	if len(mine.Items) != 2 || len(theirs.Items) != 2 || mine.Items[0].ID == theirs.Items[0].ID {
		t.Fatalf("%+v %+v", mine, theirs)
	}
	ownersItem, samsItem := mine.Items[0].ID, theirs.Items[0].ID
	must(do("GET", fmt.Sprint("/api/items/", ownersItem), "", sam...), 404, "friend opening an article they don't follow")
	must(do("POST", fmt.Sprint("/api/threads/", ownersItem), `{"text":"hi"}`, sam...), 404, "commenting on an article they can't see")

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

	// Talking.
	must(do("POST", fmt.Sprint("/api/threads/", samsItem), `{"text":"<b>look</b>"}`, sam...), 200, "commenting")
	must(do("POST", "/api/threads/0", `{"text":"hello"}`, sam...), 200, "chatting")
	must(do("POST", "/api/threads/0", `{"text":"  "}`, sam...), 422, "saying nothing")
	var threads []Thread
	read := func(who []string) {
		threads = nil
		json.Unmarshal(must(do("GET", "/api/threads", "", who...), 200, "threads").Body.Bytes(), &threads)
	}
	read(owner)
	if len(threads) != 2 || threads[0].ID != 0 || threads[0].Unread != 1 || threads[0].Name != "Samantha" || threads[1].ID != samsItem {
		t.Fatalf("%+v", threads)
	}
	must(do("GET", "/api/threads/0", "", owner...), 200, "reading the chat")
	if read(owner); threads[0].Unread != 0 || threads[1].Unread != 1 {
		t.Fatalf("%+v", threads)
	}
	if read(sam); threads[0].Unread != 0 {
		t.Fatal("your own messages shouldn't be unread")
	}
	must(do("POST", "/api/threads/0", `{"text":"hi Sam"}`, owner...), 200, "owner chatting")
	must(do("DELETE", "/api/comments/3", "", sam...), 200, "deleting someone else's comment")
	var comments []Comment
	json.Unmarshal(do("GET", "/api/threads/0", "", sam...).Body.Bytes(), &comments)
	if len(comments) != 2 {
		t.Fatal("a friend deleted the owner's comment")
	}

	// Strangers see none of it.
	for _, path := range []string{"/api/threads", "/api/threads/0", "/api/me", "/api/people/1/feeds"} {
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
	store.db.Exec(`UPDATE links SET expires = 1`)
	must(do("POST", "/api/join", `{"token":"`+late+`"}`), 422, "expired invitation")
	if _, err := store.SessionUser(t.Context(), "nope"); err != sql.ErrNoRows {
		t.Fatal(err)
	}
}

func TestFriendLimits(t *testing.T) {
	store, feeds := setup(t)
	sam, _ := store.AddPerson(me(t), "Sam")
	if _, err := feeds.Add(as(t.Context(), sam), strings.Repeat("a.example ", 1)+strings.Join(func() (l []string) {
		for i := range friendFeeds + 1 {
			l = append(l, fmt.Sprintf("a%d.example", i))
		}
		return
	}(), " ")); err == nil || !strings.Contains(err.Error(), "up to") {
		t.Fatal("a friend can add endless feeds", err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r = r.WithContext(as(r.Context(), sam))
	var err error
	for range 7 {
		err = slowDown(r, "test", 5)
	}
	if err == nil {
		t.Fatal("friends aren't slowed down")
	}
}
