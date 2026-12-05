package account

import "github.com/PeterBooker/kazari/internal/review"

var LinkFormToken = linkFormToken

// InboxThread is the byline for a thread whose first comment a wrote, and the agent prompt of a page with it alone.
func InboxThread(a review.Author, words string) (by, prompt string) {
	t := inboxThread{Number: 1, Path: "index.html", Version: 1, About: "the whole page", Words: words,
		By: byline(a), Author: promptAuthor(a)}
	return t.By, agentPrompt(inboxPage{Slug: "notes", Threads: []inboxThread{t}})
}
