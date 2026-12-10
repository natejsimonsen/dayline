// Package audio reads articles aloud with a text-to-speech model, and keeps
// track of which paragraph is being read when, so the interface can follow
// along.
package audio

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/natejsimonsen/dayline/internal/store"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// blocks are the elements the interface counts paragraphs by; see BLOCKS in web/.
var blocks = map[atom.Atom]bool{
	atom.P: true, atom.Li: true, atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true,
	atom.Pre: true, atom.Blockquote: true, atom.Figure: true, atom.Img: true, atom.Table: true,
}

// unspoken are skipped: code and tables are no fun to listen to, and footnote
// marks only interrupt.
var unspoken = map[atom.Atom]bool{atom.Pre: true, atom.Table: true, atom.Sup: true, atom.Script: true, atom.Style: true}

const maxChunk = 600 // characters per request, split at sentences, so long paragraphs can be followed

var (
	links = regexp.MustCompile(`https?://\S+`)
	space = regexp.MustCompile(`\s+`)
	// A sentence ends at . ! or ? followed by a space, optionally after a closing quote or bracket.
	sentenceEnd = regexp.MustCompile(`[.!?]["'”’)\]]?\s`)
)

// Segments splits an article into what is read aloud: a short introduction,
// then the text of each paragraph, in order.
func Segments(title, author, feed, body string) []store.Segment {
	intro := title + "."
	if author != "" {
		intro += " By " + author + "."
	}
	if feed != "" && feed != author {
		intro += " From " + feed + "."
	}
	out := []store.Segment{{Text: tidy(intro), Block: -1}}

	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return out
	}
	var (
		count = 0 // blocks seen so far, as querySelectorAll counts them
		text  strings.Builder
		owner = -1
	)
	flush := func() {
		if t := tidy(text.String()); t != "" {
			for _, chunk := range split(t, maxChunk) {
				out = append(out, store.Segment{Text: chunk, Block: owner})
			}
		}
		text.Reset()
	}
	var walk func(n *html.Node, block int)
	walk = func(n *html.Node, block int) {
		switch n.Type {
		case html.TextNode:
			if block < 0 && count > 0 { // loose text goes with the paragraph above it
				block = count - 1
			}
			if block != owner {
				flush()
				owner = block
			}
			text.WriteString(n.Data)
			return
		case html.ElementNode:
			if n.DataAtom == atom.Img && !shown(n) {
				return // the interface removes these before counting
			}
			if blocks[n.DataAtom] {
				block = count
				count++
			}
			if unspoken[n.DataAtom] {
				return
			}
			if n.DataAtom == atom.Br {
				text.WriteString(" ")
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, block)
		}
		if n.Type == html.ElementNode && blocks[n.DataAtom] {
			flush() // a paragraph ends; what follows belongs to whatever contains it
		}
	}
	walk(doc, -1)
	flush()
	return out
}

// shown reports whether the interface keeps an image: it drops ones without a
// source and tracking pixels.
func shown(img *html.Node) bool {
	for _, a := range img.Attr {
		switch {
		case a.Key == "src" && strings.TrimSpace(a.Val) == "":
			return false
		case (a.Key == "width" || a.Key == "height") && strings.TrimSpace(a.Val) == "1":
			return false
		}
	}
	for _, a := range img.Attr {
		if a.Key == "src" {
			return true
		}
	}
	return false
}

func tidy(s string) string {
	return strings.TrimSpace(space.ReplaceAllString(links.ReplaceAllString(s, ""), " "))
}

// split cuts text into pieces of about n characters at sentence ends.
func split(text string, n int) []string {
	var out []string
	for utf8.RuneCountInString(text) > n {
		cut := -1
		for _, m := range sentenceEnd.FindAllStringIndex(text, -1) {
			if utf8.RuneCountInString(text[:m[1]]) > n {
				break
			}
			cut = m[1]
		}
		if cut <= 0 { // one long sentence: cut at a space
			cut = strings.LastIndex(text[:min(len(text), n*4)], " ")
			if cut <= 0 {
				break
			}
		}
		out = append(out, strings.TrimSpace(text[:cut]))
		text = strings.TrimSpace(text[cut:])
	}
	if text != "" {
		out = append(out, text)
	}
	return out
}

// Words counts the words to be read.
func Words(segments []store.Segment) int {
	n := 0
	for _, s := range segments {
		n += len(strings.Fields(s.Text))
	}
	return n
}
