package app

import (
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/views"
)

// Commands are the client commands features add to the kazari command, one entry per
// feature; each is a struct of kong commands, placed among the command's own.
func Commands() []any {
	return []any{
		&review.Commands{},
		&views.Commands{},
	}
}

// AdminCommands are the admin commands features add to kazari admin, one entry per
// feature, as Commands.
func AdminCommands() []any {
	return []any{
		&views.AdminCommands{},
	}
}
