package app

import "github.com/PeterBooker/kazari/internal/review"

// Commands are the client commands features add to the kazari command, one entry per
// feature; each is a struct of kong commands, placed among the command's own.
func Commands() []any {
	return []any{
		&review.Commands{},
	}
}
