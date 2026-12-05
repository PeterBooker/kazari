package account

import "github.com/PeterBooker/kazari/internal/review"

// LinkFormToken is the value a link's form carries for the link token.
var LinkFormToken = linkFormToken

// InboxThread is the byline the inbox shows for a thread whose first
// comment a wrote, and the agent prompt of a page with that thread alone.
func InboxThread(a review.Author, words string) (by, prompt string) {
	t := inboxThread{Number: 1, Path: "index.html", Version: 1, About: "the whole page", Words: words,
		By: byline(a), Author: promptAuthor(a)}
	return t.By, agentPrompt(inboxPage{Slug: "notes", Threads: []inboxThread{t}})
}
