package audio

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/natejsimonsen/dayline/internal/feeds"
	"github.com/natejsimonsen/dayline/internal/store"
	"github.com/natejsimonsen/dayline/internal/viewer"
)

// fakeMP3 is what the voice model sends: an ID3 tag, an Info frame, then
// silent MPEG-2 layer III frames at 24 kHz, mono, 128 kbps.
func fakeMP3(frames int) []byte {
	var b bytes.Buffer
	b.Write([]byte{'I', 'D', '3', 4, 0, 0, 0, 0, 0, 5, 1, 2, 3, 4, 5})
	frame := func(tag string) {
		f := make([]byte, 384)
		copy(f, []byte{0xFF, 0xF3, 0xC4, 0xC4})
		copy(f[13:], tag)
		b.Write(f)
	}
	frame("Info")
	for range frames {
		frame("")
	}
	return b.Bytes()
}

func TestSegments(t *testing.T) {
	body := `<p>First <a href="https://x.example">link</a> https://x.example/y here.</p>
		<img src=""><img src="pixel" width="1"><img src="real.png">
		<ul><li>One</li><li>Two<p>Inside</p>after</li></ul>
		<pre>code()</pre><table><tr><td>cell</td></tr></table>
		<blockquote><p>Quoted<sup>1</sup></p></blockquote>loose`
	got := Segments("Title", "Ann", "Blog", body)
	want := []store.Segment{
		{Text: "Title. By Ann. From Blog.", Block: -1},
		{Text: "First link here.", Block: 0},
		// The empty and 1px images aren't counted, as the interface removes them; real.png is block 1.
		{Text: "One", Block: 2}, {Text: "Two", Block: 3}, {Text: "Inside", Block: 4}, {Text: "after", Block: 3},
		// pre is 5 and table 6, both unspoken; blockquote 7.
		{Text: "Quoted", Block: 8},
		{Text: "loose", Block: 8},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

func TestSplitLongParagraphs(t *testing.T) {
	text := strings.Repeat("This is a sentence of medium length. ", 60)
	pieces := split(strings.TrimSpace(text), 600)
	if len(pieces) < 3 || strings.Join(pieces, " ") != strings.TrimSpace(text) {
		t.Fatal(len(pieces))
	}
	for _, p := range pieces {
		if len(p) > 600 || !strings.HasSuffix(p, ".") {
			t.Fatalf("%d %q", len(p), p)
		}
	}
	if got := split(strings.Repeat("x", 2000), 600); len(got) != 1 {
		t.Fatal("a word with no spaces can't be split", len(got))
	}
}

func TestJoin(t *testing.T) {
	var j Joiner
	starts := []float64{}
	for _, n := range []int{100, 50, 25} {
		start, err := j.Add(fakeMP3(n))
		if err != nil {
			t.Fatal(err)
		}
		starts = append(starts, start)
	}
	perFrame := 576.0 / 24000
	if fmt.Sprint(starts) != fmt.Sprint([]float64{0, 100 * perFrame, 150 * perFrame}) || math.Abs(j.Seconds()-175*perFrame) > 1e-9 {
		t.Fatal(starts, j.Seconds())
	}
	out := j.Bytes()
	h, ok := parseHeader(out)
	if !ok || !isTag(out[:h.length()], h) || string(out[13:17]) != "Xing" {
		t.Fatal("no Xing header first")
	}
	if frames := binary.BigEndian.Uint32(out[21:]); frames != 175 {
		t.Fatal("frames", frames)
	}
	if size := binary.BigEndian.Uint32(out[25:]); int(size) != len(out) {
		t.Fatal("bytes", size, len(out))
	}
	toc := out[29:129]
	for i := 1; i < 100; i++ {
		if toc[i] < toc[i-1] {
			t.Fatal("the seek table goes backwards", toc)
		}
	}
	if len(out) != h.length()+175*384 {
		t.Fatal("tags weren't left out", len(out))
	}
	if _, err := j.Add([]byte("not sound")); err == nil {
		t.Fatal("accepted junk")
	}
}

func TestMaker(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	owner := viewer.As(t.Context(), viewer.Owner)
	asked := []string{}
	fail := false
	voice := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Input, Voice, Model string }
		json.NewDecoder(r.Body).Decode(&in)
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		asked = append(asked, in.Input)
		w.Write(fakeMP3(10 + len(in.Input)))
	}))
	defer voice.Close()
	dir := filepath.Join(t.TempDir(), "audio")
	m, err := NewMaker(db, feeds.New(db, true), NewTTS(voice.URL, "", "kokoro", "af_heart"), dir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id, _, _ := db.AddFeed(owner, "https://example.com/f", "Blog", "")
	long := "<p>" + strings.Repeat("Plenty of words to read aloud here. ", 20) + "</p><p>The end.</p>"
	db.SaveItems(owner, id, []store.Item{
		{GUID: "today", Title: "Today", Content: long, Published: time.Now().Unix()},
		{GUID: "short", Title: "Short", Content: "<p>Hi.</p>", Published: time.Now().Unix() - 1},
		{GUID: "old", Title: "Old", Content: long, Published: time.Now().AddDate(0, 0, -3).Unix()},
	})
	today := time.Now().Add(-time.Hour)

	next := func() int64 {
		t.Helper()
		id, err := db.NextAudio(owner, today, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	fail = true // the voice model is down: it goes back in line
	if got := next(); got != 1 || !isEngine(m.make(owner, got)) {
		t.Fatal("engine trouble not noticed")
	}
	fail = false
	if got := next(); got != 1 {
		t.Fatal("the article lost its place in line", got)
	}
	if err := m.make(owner, 1); err != nil {
		t.Fatal(err)
	}
	if got := next(); got != 2 {
		t.Fatal(got)
	}
	m.make(owner, 2)
	if _, err := db.NextAudio(owner, today, time.Hour); err == nil {
		t.Fatal("old articles are read aloud without being asked for")
	}

	a, err := db.Audio(owner, 1)
	if err != nil || len(a.Segments) != 4 || a.Segments[0].Block != -1 || a.Segments[2].Block != 0 || a.Segments[3].Text != "The end." || a.Segments[3].Start <= a.Segments[2].Start || a.Voice != "af_heart" {
		t.Fatalf("%+v %v", a, err)
	}
	if info, err := os.Stat(m.Path(1)); err != nil || info.Size() == 0 {
		t.Fatal("no file", err)
	}
	if _, err := db.Audio(owner, 2); err == nil {
		t.Fatal("a two-word article was read aloud")
	}
	if it, _ := db.Item(owner, 1); it.Listen != "ready" {
		t.Fatal(it.Listen)
	}
	if ok, _ := m.Want(owner, 3); !ok {
		t.Fatal("couldn't ask for an old article")
	}
	if it, _ := db.Item(owner, 3); it.Listen != "making" || next() != 3 {
		t.Fatal(it.Listen)
	}

	// Recordings nobody has used for a while go, and so do files of deleted articles.
	os.WriteFile(filepath.Join(dir, "999.mp3"), []byte("x"), 0o600)
	m.keep = -time.Minute
	m.tidy(owner)
	if _, err := os.Stat(m.Path(1)); !os.IsNotExist(err) {
		t.Fatal("old recording kept")
	}
	if _, err := os.Stat(filepath.Join(dir, "999.mp3")); !os.IsNotExist(err) {
		t.Fatal("orphan kept")
	}
}
