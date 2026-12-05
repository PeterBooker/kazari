package review

import "github.com/PeterBooker/kazari/internal/errcode"

var (
	ErrThreadNotFound  = errcode.New(errcode.ThreadNotFound, "thread not found")
	ErrCommentNotFound = errcode.New(errcode.NotFound, "comment not found")
	ErrGuestNotFound   = errcode.New(errcode.NotFound, "guest not found")
	ErrThreadClaimed   = errcode.New(errcode.ThreadClaimed, "another credential is working on this thread")
	ErrCommentLimit    = errcode.New(errcode.CommentLimit, "comment limit reached")
	ErrDisabled        = errcode.New(errcode.ReviewDisabled, "review is turned off on this instance")
	ErrInvalid         = errcode.New(errcode.InvalidArgument, "invalid comment")
	ErrForbidden       = errcode.New(errcode.Forbidden, "not allowed")
	ErrAnchorMismatch  = errcode.New(errcode.AnchorMismatch, "the quote is not in the file")
)

// Errorf returns a copy of the sentinel with a formatted message.
func Errorf(sentinel *errcode.Error, format string, args ...any) error {
	return errcode.Errorf(sentinel, format, args...)
}
