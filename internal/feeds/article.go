package feeds

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/natejsimonsen/dayline/internal/store"
)

// These match isTeaser and bodyOf in web/, so the server reads aloud what the
// interface shows.

var readMore = regexp.MustCompile(`(?i)((keep|continue) reading|read (more|on)|\[?…\]?|\[\.\.\.\])[\s.→»]*$`)

// IsTeaser reports whether a feed sent only a link or the opening lines.
func IsTeaser(it store.Item) bool {
	text := Plain(it.Content)
	return utf8.RuneCountInString(text) < 1200 || readMore.MatchString(text)
}

// Body is an article's HTML: the page's text if it adds anything, since a
// paywalled page may hold less than the feed.
func Body(it store.Item) string {
	teaser := utf8.RuneCountInString(Plain(it.Content))
	if utf8.RuneCountInString(Plain(it.Full)) <= teaser {
		return it.Content
	}
	if teaser < 60 && strings.Contains(it.Content, "<a ") { // often just a comments link
		return it.Full + it.Content
	}
	return it.Full
}
