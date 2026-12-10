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
	Revalidated   = revalidated
)

func AcceptWeight(values []string, name string) float64 {
	return parseAcceptEncoding(values).of(name)
}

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

func Reviewed(src []byte, file string) (page []byte, at int) {
	off := insertAt(bytes.NewReader(src), int64(len(src)))
	return slices.Concat(src[:off], reviewScript(file), src[off:]), int(off)
}

func ReviewScript(file string) []byte { return reviewScript(file) }
