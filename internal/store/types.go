package store

type Feed struct {
	ID           int64  `json:"id"`
	URL          string `json:"url"`
	Title        string `json:"title"`
	SiteURL      string `json:"siteUrl"`
	Error        string `json:"error"`
	Unread       int    `json:"unread"`
	ETag         string `json:"-"`
	LastModified string `json:"-"`
}

type Item struct {
	ID        int64     `json:"id"`
	FeedID    int64     `json:"feedId"`
	FeedTitle string    `json:"feedTitle"`
	GUID      string    `json:"-"`
	URL       string    `json:"url"`
	Title     string    `json:"title"`
	Author    string    `json:"author,omitempty"`
	Content   string    `json:"content,omitempty"`
	Full      string    `json:"full,omitempty"`
	AudioURL  string    `json:"audioUrl,omitempty"` // a podcast's own audio
	Published int64     `json:"published"`
	Read      bool      `json:"read"`
	Saved     bool      `json:"saved"`
	Progress  *Progress `json:"progress,omitempty"`
	LooksAI   bool      `json:"looksAI,omitempty"` // scored above LabelAbove
	ReadAt    int64     `json:"readAt,omitempty"`
	Comments  int       `json:"comments,omitempty"`
	Group     string    `json:"group,omitempty"`  // a group id from the ai package
	Listen    string    `json:"listen,omitempty"` // read aloud: "ready", "making", or ""
}

// Progress is your place in an article.
type Progress struct {
	// The paragraph at the top of the screen, counting from 0, plus how far
	// through it. Unlike a scroll position, it's the same on every screen size.
	Block   float64 `json:"block"`
	Percent int     `json:"percent"`
	At      int64   `json:"at"` // when, in unix milliseconds
}

// Writer is who is behind a feed.
type Writer struct {
	Bio    string `json:"bio"`
	Source string `json:"source"` // the page the bio came from
}

// AICheck is a guess at whether generative AI wrote an article.
type AICheck struct {
	Score   int      `json:"score"`   // 0 (a person) to 100 (AI); -1 when there's too little to go on
	Reasons []string `json:"reasons"` // why, shortest first
	Words   int      `json:"-"`       // length of the text checked, to notice when it changes
}

type ItemQuery struct {
	View   string // "unread", "read", "saved", "reading" (started but not finished), "listen", or anything else for all
	FeedID int64  // 0 for every feed
	Group  string // "" for every group
	Search string
	Since  int64 // unix seconds; 0 for no limit
	// Cursor: the last item of the previous page. Zero values start at the top.
	BeforeTime, BeforeID int64
	Limit                int
}

type Stats struct {
	Feeds     int `json:"feeds"`
	Unread    int `json:"unread"`
	Favorites int `json:"favorites"`
}

// FeedHealth is a feed with what metrics need to know about it.
type FeedHealth struct {
	ID               int64
	Title, Error     string
	Articles, Unread int
	Newest           int64 // unix seconds
}

type Person struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Seen  int64  `json:"seen"`
	Feeds int    `json:"feeds"`
}

type PersonFeed struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Following bool   `json:"following"` // whether the viewer follows it too
}

// Comment is a note on an article, a reply to one, or a note on a highlighted passage.
type Comment struct {
	ID       int64  `json:"id"`
	ItemID   int64  `json:"-"`
	UserID   int64  `json:"userId"`
	Name     string `json:"name"`
	Text     string `json:"text"`
	At       int64  `json:"at"`
	ParentID int64  `json:"parentId"` // 0 at the top level
	Quote    string `json:"quote"`    // the highlighted text, if any
	Block    int    `json:"block"`    // the paragraph the quote is in, or -1
}

// InboxEntry is someone else's comment, as listed in the inbox.
type InboxEntry struct {
	Comment
	ItemID int64  `json:"itemId"`
	Title  string `json:"title"`
	Unread bool   `json:"unread"`
	ToMe   bool   `json:"toMe"` // a reply to you, or on an article you commented on
}

type Inbox struct {
	Unread  int          `json:"unread"`
	Entries []InboxEntry `json:"entries"`
}

// Segment is a stretch of an article read aloud.
type Segment struct {
	Text  string  `json:"text"`
	Start float64 `json:"start"` // seconds into the recording
	Block int     `json:"block"` // the paragraph, as the interface counts them; -1 for the title
}

// Audio is an article read aloud.
type Audio struct {
	ItemID   int64     `json:"-"`
	Voice    string    `json:"voice"`
	Seconds  float64   `json:"duration"`
	Segments []Segment `json:"segments"`
	At       int64     `json:"-"` // when it was made
}
