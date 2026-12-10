package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	readability "codeberg.org/readeck/go-readability/v2"
	"github.com/microcosm-cc/bluemonday"
	"github.com/mmcdole/gofeed"
	"go.opentelemetry.io/otel/attribute"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

const (
	maxBody     = 15 << 20
	concurrency = 8
	// Articles older than this arrive already read when you add a feed.
	freshFor = 30 * 24 * time.Hour
)

var (
	// Everything shown in the reader goes through this: no scripts, styles or forms.
	sanitizer = bluemonday.UGCPolicy()
	stripTags = bluemonday.StrictPolicy()
	spaces    = regexp.MustCompile(`\s+`)
	cgnat     = netip.MustParsePrefix("100.64.0.0/10") // also Tailscale's range
)

type Feeds struct {
	store      *Store
	client     *http.Client
	refreshing sync.Mutex
}

func NewFeeds(store *Store, allowPrivate bool) *Feeds {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	if !allowPrivate {
		dialer.Control = publicOnly
	}
	return &Feeds{store: store, client: &http.Client{
		Timeout:   25 * time.Second,
		Transport: &http.Transport{DialContext: dialer.DialContext, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: time.Minute},
	}}
}

// publicOnly stops a feed or a redirect from making the server fetch things on
// your own network.
func publicOnly(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := ap.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || cgnat.Contains(ip) {
		return errors.New("that address is on a private network")
	}
	return nil
}

// ---- fetching

type page struct {
	url    *url.URL // after redirects
	body   []byte
	header http.Header
}

var errNotModified = errors.New("not modified")

func (f *Feeds) get(ctx context.Context, addr, etag, lastModified string) (_ *page, err error) {
	host := ""
	if u, err := url.Parse(addr); err == nil {
		host = u.Host // not the whole address, which can contain a private key
	}
	ctx, done := step(ctx, "fetch", attribute.String("server.address", host))
	defer func() {
		if errors.Is(err, errNotModified) {
			done(nil)
		} else {
			done(err)
		}
	}()
	req, err := http.NewRequestWithContext(ctx, "GET", addr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Dayline/1.0; feed reader)")
	req.Header.Set("Accept", "application/atom+xml, application/rss+xml, application/feed+json, application/xml;q=0.9, text/html;q=0.8, */*;q=0.5")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}
	res, err := f.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			if ue.Timeout() {
				return nil, errors.New("the site took too long to answer")
			}
			return nil, ue.Err
		}
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotModified {
		return nil, errNotModified
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the site answered %s", res.Status)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, errors.New("the response is too large")
	}
	return &page{res.Request.URL, body, res.Header}, nil
}

func parse(p *page) (*gofeed.Feed, error) {
	return gofeed.NewParser().Parse(bytes.NewReader(p.body))
}

// RefreshAll fetches every feed and returns the number of new articles.
func (f *Feeds) RefreshAll(ctx context.Context) int {
	f.refreshing.Lock()
	defer f.refreshing.Unlock()
	start := time.Now()
	ctx, done := step(ctx, "refresh all feeds")
	feeds, err := f.store.FollowedFeeds(ctx)
	defer func() { done(err) }()
	if err != nil {
		slog.ErrorContext(ctx, "refresh", "error", err)
		return 0
	}
	var failed atomic.Int64
	var total atomic.Int64
	forEach(feeds, func(feed Feed) {
		n, err := f.refresh(ctx, feed)
		if err != nil && ctx.Err() == nil {
			failed.Add(1)
			slog.WarnContext(ctx, "feed failed", "feed", feed.Title, "error", err)
			f.store.FeedError(ctx, feed.ID, err.Error())
		}
		total.Add(int64(n))
	})
	if ctx.Err() == nil {
		refreshSeconds.Observe(time.Since(start).Seconds())
		lastRefresh.SetToCurrentTime()
		articlesAdded.Add(float64(total.Load()))
		slog.InfoContext(ctx, "refreshed", "feeds", len(feeds), "new", total.Load(), "failed", failed.Load(), "ms", time.Since(start).Milliseconds())
	}
	return int(total.Load())
}

func (f *Feeds) refresh(ctx context.Context, feed Feed) (added int, err error) {
	ctx, done := step(ctx, "refresh feed", attribute.String("feed", feed.Title), attribute.Int64("feed.id", feed.ID))
	start, result := time.Now(), "ok"
	defer func() {
		if err != nil {
			result = "error"
		}
		fetchSeconds.WithLabelValues(result).Observe(time.Since(start).Seconds())
		done(err)
	}()
	p, err := f.get(ctx, feed.URL, feed.ETag, feed.LastModified)
	if errors.Is(err, errNotModified) {
		result = "unchanged"
		return 0, f.store.FeedError(ctx, feed.ID, "")
	}
	if err != nil {
		return 0, err
	}
	parsed, err := parse(p)
	if err != nil {
		return 0, errors.New("this is no longer a readable feed")
	}
	return f.save(ctx, feed.ID, p, parsed)
}

func (f *Feeds) save(ctx context.Context, id int64, p *page, parsed *gofeed.Feed) (int, error) {
	now := time.Now()
	items := make([]Item, 0, len(parsed.Items))
	for _, it := range parsed.Items {
		if it != nil {
			items = append(items, convert(it, now))
		}
	}
	added, err := f.store.SaveItems(ctx, id, items)
	if err != nil {
		return 0, err
	}
	// Recorded last, so a failed save is fetched again rather than skipped as unchanged.
	return added, f.store.FeedFetched(ctx, id, plain(parsed.Title), webURL(parsed.Link), p.header.Get("ETag"), p.header.Get("Last-Modified"))
}

func convert(in *gofeed.Item, now time.Time) Item {
	out := Item{URL: webURL(in.Link), Title: plain(in.Title), Content: in.Content}
	if out.Content == "" {
		out.Content = in.Description
	}
	if out.Content == "" {
		// YouTube keeps descriptions in media:group.
		for _, group := range in.Extensions["media"]["group"] {
			for _, d := range group.Children["description"] {
				out.Content = strings.ReplaceAll(html.EscapeString(d.Value), "\n", "<br>")
			}
		}
	}
	out.Content = sanitizer.Sanitize(out.Content)
	if out.Title == "" { // microblogs have no titles
		text := []rune(plain(out.Content))
		if len(text) > 110 {
			text = append(text[:110], '…')
		}
		out.Title = string(text)
	}
	if out.Title == "" {
		out.Title = "Untitled"
	}
	if len(in.Authors) > 0 && in.Authors[0] != nil {
		out.Author = plain(in.Authors[0].Name)
	}
	for _, e := range in.Enclosures {
		if strings.HasPrefix(e.Type, "audio/") {
			out.AudioURL = webURL(e.URL)
			break
		}
	}
	date := now
	if in.PublishedParsed != nil {
		date = *in.PublishedParsed
	} else if in.UpdatedParsed != nil {
		date = *in.UpdatedParsed
	}
	if date.Unix()%86400 == 0 { // only a date was given; noon UTC is that same day nearly everywhere
		date = date.Add(12 * time.Hour)
	}
	if date.After(now) { // keep misdated posts from sticking to the top
		date = now
	}
	out.Published = date.Unix()

	for _, guid := range []string{in.GUID, in.Link, in.Title, out.Title} {
		if out.GUID = guid; guid != "" {
			break
		}
	}
	return out
}

// plain turns HTML into one line of text.
func plain(s string) string {
	return strings.TrimSpace(spaces.ReplaceAllString(html.UnescapeString(stripTags.Sanitize(s)), " "))
}

// webURL drops anything that isn't an http(s) link, such as javascript: URLs.
func webURL(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.String()
}

// FullText pulls the readable article out of the item's web page.
func (f *Feeds) FullText(ctx context.Context, it Item) (text string, err error) {
	defer func() { fullTexts.WithLabelValues(resultOf(err)).Inc() }()
	if it.URL == "" {
		return "", errors.New("this article has no link")
	}
	p, err := f.get(ctx, it.URL, "", "")
	if err != nil {
		return "", err
	}
	r, err := charset.NewReader(bytes.NewReader(p.body), p.header.Get("Content-Type"))
	if err != nil {
		return "", err
	}
	article, err := readability.FromReader(r, p.url)
	if err != nil || article.Node == nil {
		return "", errors.New("no article text found on that page")
	}
	var buf bytes.Buffer
	if err := article.RenderHTML(&buf); err != nil {
		return "", err
	}
	clean := sanitizer.Sanitize(buf.String())
	if plain(clean) == "" {
		return "", errors.New("no article text found on that page")
	}
	return clean, f.store.SetFull(ctx, it.ID, clean)
}

// ---- adding

type AddResult struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	New   bool   `json:"new"`
	Error string `json:"error,omitempty"`
}

// Add subscribes to everything in text, which is either an OPML file or links
// separated by whitespace. Links may point at feeds or at ordinary websites.
func (f *Feeds) Add(ctx context.Context, text string) ([]AddResult, error) {
	if strings.Contains(text, "<opml") {
		outlines, err := parseOPML(text)
		if err != nil {
			return nil, err
		}
		if err := f.roomFor(ctx, len(outlines)); err != nil {
			return nil, err
		}
		results := make([]AddResult, len(outlines))
		forEach(indexes(len(outlines)), func(i int) { results[i] = f.addKnown(ctx, outlines[i]) })
		return results, nil
	}
	links := findLinks(text)
	if len(links) == 0 {
		return nil, errors.New("no links found")
	}
	if err := f.roomFor(ctx, len(links)); err != nil {
		return nil, err
	}
	results := make([]AddResult, len(links))
	forEach(indexes(len(links)), func(i int) { results[i] = f.addLink(ctx, links[i]) })
	return results, nil
}

// roomFor stops friends from giving the server an unreasonable number of feeds to fetch.
func (f *Feeds) roomFor(ctx context.Context, more int) error {
	if viewer(ctx) == ownerID {
		return nil
	}
	have, err := f.store.Feeds(ctx)
	if err == nil && len(have)+more > friendFeeds {
		err = fmt.Errorf("you can follow up to %d feeds", friendFeeds)
	}
	return err
}

// addKnown subscribes to a feed from OPML. It is kept even when it can't be
// fetched right now, so an import never loses feeds to a slow site.
func (f *Feeds) addKnown(ctx context.Context, o outline) AddResult {
	res := AddResult{URL: o.XMLURL, Title: o.name()}
	addr := webURL(o.XMLURL)
	if addr == "" {
		res.Error = "not a web link"
		return res
	}
	id, added, err := f.store.AddFeed(ctx, addr, o.name(), webURL(o.HTMLURL))
	res.New = added
	if err == nil && added {
		if _, err := f.refresh(ctx, Feed{ID: id, URL: addr}); err != nil {
			f.store.FeedError(ctx, id, err.Error())
		}
	}
	if err != nil {
		res.Error = err.Error()
	}
	return res
}

func (f *Feeds) addLink(ctx context.Context, link string) AddResult {
	res := AddResult{URL: link, Title: link}
	p, parsed, err := f.discover(ctx, link)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if t := plain(parsed.Title); t != "" {
		res.Title = t
	} else {
		res.Title = p.url.Host
	}
	id, added, err := f.store.AddFeed(ctx, p.url.String(), res.Title, webURL(parsed.Link))
	res.New = added
	if err == nil {
		_, err = f.save(ctx, id, p, parsed)
	}
	if err != nil {
		res.Error = err.Error()
	}
	return res
}

// discover finds the feed at a link: the link itself, a feed the page
// advertises, or one at a usual address.
func (f *Feeds) discover(ctx context.Context, link string) (*page, *gofeed.Feed, error) {
	p, err := f.get(ctx, link, "", "")
	if err != nil {
		return nil, nil, err
	}
	if parsed, err := parse(p); err == nil {
		return p, parsed, nil
	}
	candidates := advertised(p)
	for _, path := range []string{"/feed", "/rss.xml", "/feed.xml", "/atom.xml", "/index.xml"} {
		candidates = append(candidates, p.url.ResolveReference(&url.URL{Path: path}).String())
	}
	for _, c := range candidates {
		cp, err := f.get(ctx, c, "", "")
		if err != nil {
			continue
		}
		if parsed, err := parse(cp); err == nil {
			return cp, parsed, nil
		}
	}
	return nil, nil, errors.New("no feed found there")
}

// advertised lists a page's <link rel="alternate" type="...rss/atom/json..."> feeds.
func advertised(p *page) []string {
	var found []string
	z := xhtml.NewTokenizer(bytes.NewReader(p.body))
	for {
		switch z.Next() {
		case xhtml.ErrorToken:
			return found
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			t := z.Token()
			if t.Data != "link" {
				continue
			}
			attr := map[string]string{}
			for _, a := range t.Attr {
				attr[a.Key] = a.Val
			}
			kind := strings.ToLower(attr["type"])
			isFeed := strings.Contains(kind, "rss") || strings.Contains(kind, "atom") || strings.Contains(kind, "feed+json")
			if !isFeed || !strings.Contains(strings.ToLower(attr["rel"]), "alternate") {
				continue
			}
			if u, err := p.url.Parse(attr["href"]); err == nil {
				found = append(found, u.String())
			}
		}
	}
}

func findLinks(text string) []string {
	var links []string
	seen := map[string]bool{}
	for _, word := range strings.Fields(text) {
		word = strings.Trim(word, `<>()[]"',;`)
		if strings.HasPrefix(word, "#") || !strings.Contains(word, ".") {
			continue
		}
		if !strings.Contains(word, "://") {
			word = "https://" + word
		}
		if link := webURL(word); link != "" && !seen[link] {
			seen[link] = true
			links = append(links, link)
		}
	}
	return links
}

// ---- OPML

type outline struct {
	Text     string    `xml:"text,attr"`
	Title    string    `xml:"title,attr,omitempty"`
	Type     string    `xml:"type,attr,omitempty"`
	XMLURL   string    `xml:"xmlUrl,attr,omitempty"`
	HTMLURL  string    `xml:"htmlUrl,attr,omitempty"`
	Outlines []outline `xml:"outline"`
}

func (o outline) name() string {
	if o.Title != "" {
		return o.Title
	}
	return o.Text
}

type opml struct {
	XMLName  xml.Name  `xml:"opml"`
	Version  string    `xml:"version,attr"`
	Title    string    `xml:"head>title"`
	Outlines []outline `xml:"body>outline"`
}

// parseOPML returns every feed in the file, flattening folders.
func parseOPML(text string) ([]outline, error) {
	var doc opml
	d := xml.NewDecoder(strings.NewReader(text))
	d.Strict = false
	// The browser already decoded the file to UTF-8, whatever its header claims.
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	if err := d.Decode(&doc); err != nil {
		return nil, fmt.Errorf("that OPML file can't be read: %w", err)
	}
	var feeds []outline
	var walk func([]outline)
	walk = func(list []outline) {
		for _, o := range list {
			if o.XMLURL != "" {
				feeds = append(feeds, o)
			}
			walk(o.Outlines)
		}
	}
	walk(doc.Outlines)
	if len(feeds) == 0 {
		return nil, errors.New("that OPML file has no feeds in it")
	}
	return feeds, nil
}

func writeOPML(w io.Writer, feeds []Feed) error {
	doc := opml{Version: "2.0", Title: "Dayline feeds"}
	for _, f := range feeds {
		if f.URL == "" { // followed from a friend, whose address for it may be private
			continue
		}
		doc.Outlines = append(doc.Outlines, outline{Text: f.Title, Title: f.Title, Type: "rss", XMLURL: f.URL, HTMLURL: f.SiteURL})
	}
	io.WriteString(w, xml.Header)
	e := xml.NewEncoder(w)
	e.Indent("", "  ")
	return e.Encode(doc)
}

// ---- helpers

func indexes(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

// forEach runs fn over list, a few at a time, and waits for all of them.
func forEach[T any](list []T, fn func(T)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, concurrency)
	for _, v := range list {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			fn(v)
		}()
	}
	wg.Wait()
}
