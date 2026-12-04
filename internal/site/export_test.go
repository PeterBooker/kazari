package site

import (
	"bytes"
	"slices"
)

const MaxCompressSize = maxCompressSize

var (
	CanonicalLink = canonicalLink
	NoneMatch     = noneMatch
	Match         = match
)

// AcceptWeight is the weight Accept-Encoding field values give a coding.
func AcceptWeight(values []string, name string) float64 {
	return parseAcceptEncoding(values).of(name)
}

// CodingETag is the ETag of a file's representation in the coding name.
func CodingETag(hash, name string) string {
	return `"` + hash + "-" + name + `"`
}

var (
	RenderMarkdown = renderMarkdown
	Renderable     = renderable
	WantsHTML      = wantsHTML
)

const (
	MaxMarkdownSize = maxMarkdownSize
	MaxMarkdownPage = maxMarkdownPage
)

// Reviewed is the page a review host makes of src, the stored file at file,
// and where in src it put the review script.
func Reviewed(src []byte, file string) (page []byte, at int) {
	off := insertAt(bytes.NewReader(src), int64(len(src)))
	return slices.Concat(src[:off], reviewScript(file), src[off:]), int(off)
}

// ReviewScript is the tag a review host adds to the page made from file.
func ReviewScript(file string) []byte { return reviewScript(file) }
