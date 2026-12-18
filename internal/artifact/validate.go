package artifact

import (
	"fmt"
	"mime"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/PeterBooker/kazari/internal/csp"
)

const (
	SlugMinLen       = 3
	SlugMaxLen       = 63
	PathMaxBytes     = 1024
	SegmentMaxBytes  = 255
	MetaKeyMaxLen    = 64
	MetaValueMaxLen  = 4096
	DefaultMaxPairs  = 64
	DefaultMaxFiles  = 2000
	VersionSeparator = "--v" // <slug>--v<N>.<base>
	HostLabelMax     = 63    // longest DNS label
	// ReservedDir is answered by the server on every artifact host (sign-in,
	// share links); no file may live under it.
	ReservedDir = ".kazari"

	// Kept short because every listing returns them.
	NameMaxBytes        = 256
	DescriptionMaxBytes = 4096
	LabelMaxBytes       = 256

	// FileChargeBytes is added to a file's content size in the owner's usage,
	// about the database page its row takes; without it empty files and
	// carried rows would cost nothing.
	FileChargeBytes = 4096
	MaxListedFiles  = 5000 // one page of ListFiles
)

var (
	slugRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	metaKeyRe = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)
)

// ValidateSlug allows lower-case letters, digits and single hyphens ("--"
// marks version hosts), 3 to 63 characters. The error suggests a valid slug
// when it can.
func ValidateSlug(slug string, reserved []string) error {
	var msg string
	switch {
	case len(slug) < SlugMinLen:
		msg = fmt.Sprintf("slug %q is shorter than %d characters", slug, SlugMinLen)
	case len(slug) > SlugMaxLen:
		msg = fmt.Sprintf("slug %q is longer than %d characters", slug, SlugMaxLen)
	case !slugRe.MatchString(slug):
		msg = fmt.Sprintf("slug %q must be lower-case letters a-z, digits and hyphens, starting and ending "+
			"with a letter or digit", slug)
	case strings.Contains(slug, "--"):
		msg = fmt.Sprintf("slug %q may not contain \"--\"", slug)
	case slices.Contains(reserved, slug):
		return Errorf(ErrInvalidSlug, "slug %q is reserved", slug)
	default:
		return nil
	}
	if s := SuggestSlug(slug); s != "" && !slices.Contains(reserved, s) {
		msg += fmt.Sprintf("; %q would do", s)
	}
	return Errorf(ErrInvalidSlug, "%s", msg)
}

// SuggestSlug is "" when nothing valid remains, and never s itself.
func SuggestSlug(s string) string {
	var b strings.Builder
	hyphen := false
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if hyphen && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			hyphen = false
			continue
		}
		hyphen = true
	}
	out := b.String()
	if len(out) > SlugMaxLen {
		out = strings.TrimRight(out[:SlugMaxLen], "-")
	}
	if out == s || len(out) < SlugMinLen {
		return ""
	}
	return out
}

// ValidatePath returns p cleaned, rejecting anything that could escape or
// confuse the serving path. Leading slashes are dropped, as a browser reads them.
func ValidatePath(p string) (string, error) {
	if p == "" {
		return "", Errorf(ErrInvalidPath, "empty path")
	}
	if len(p) > PathMaxBytes {
		return "", Errorf(ErrInvalidPath, "path longer than %d bytes", PathMaxBytes)
	}
	orig := p
	if p = strings.TrimLeft(p, "/"); p == "" {
		return "", Errorf(ErrInvalidPath, "path %q names the root directory, not a file", orig)
	}
	if strings.HasSuffix(p, "/") {
		return "", Errorf(ErrInvalidPath, "path %q names a directory", p)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || r == '\\' || r == 0xfffd {
			return "", Errorf(ErrInvalidPath, "path %q contains an invalid character", p)
		}
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", Errorf(ErrInvalidPath, "path %q escapes the bundle", p)
	}
	for seg := range strings.SplitSeq(clean, "/") {
		if seg == ".." {
			return "", Errorf(ErrInvalidPath, "path %q escapes the bundle", p)
		}
		if len(seg) > SegmentMaxBytes {
			return "", Errorf(ErrInvalidPath, "path segment longer than %d bytes", SegmentMaxBytes)
		}
	}
	if clean == ReservedDir || strings.HasPrefix(clean, ReservedDir+"/") {
		return "", Errorf(ErrInvalidPath, "path %q is under %s/, which the server reserves", p, ReservedDir)
	}
	return clean, nil
}

// ValidateMetadata: maxPairs <= 0 means DefaultMaxPairs.
func ValidateMetadata(m map[string]string, maxPairs int) error {
	if maxPairs <= 0 {
		maxPairs = DefaultMaxPairs
	}
	if len(m) > maxPairs {
		return Errorf(ErrInvalidMetadata, "more than %d metadata pairs", maxPairs)
	}
	for k, v := range m {
		if err := ValidateMetadataPair(k, v); err != nil {
			return err
		}
	}
	return nil
}

// ValidateMetadataPair requires "kazari." keys to be known, with valid values.
func ValidateMetadataPair(k, v string) error {
	if !metaKeyRe.MatchString(k) {
		return Errorf(ErrInvalidMetadata, "metadata key %q must match %s", k, metaKeyRe.String())
	}
	if len(v) > MetaValueMaxLen {
		return Errorf(ErrInvalidMetadata, "metadata value for %q longer than %d bytes", k, MetaValueMaxLen)
	}
	if !strings.HasPrefix(k, "kazari.") {
		return nil
	}
	switch k {
	case MetaSPA, MetaIndexable:
		if v != "true" && v != "false" {
			return Errorf(ErrInvalidMetadata, "metadata %s must be \"true\" or \"false\"", k)
		}
	case MetaCSP:
		// Sent verbatim as a response header: no line breaks, NUL or bytes a
		// proxy might mangle.
		if !printableASCII(v) {
			return Errorf(ErrInvalidMetadata, "metadata %s must be printable ASCII on one line", k)
		}
		if err := csp.ValidateAddition(v); err != nil {
			return Errorf(ErrInvalidMetadata, "metadata %s adds sources to the instance policy: %v", k, err)
		}
	case MetaFrameAncestors:
		if !printableASCII(v) {
			return Errorf(ErrInvalidMetadata, "metadata %s must be printable ASCII on one line", k)
		}
		if err := csp.ValidateFrameAncestors(v); err != nil {
			return Errorf(ErrInvalidMetadata, "metadata %s lists the sites that may frame the page: %v", k, err)
		}
	case MetaKeepVersions:
		if _, err := ParseKeepVersions(v); err != nil {
			return Errorf(ErrInvalidMetadata, "metadata %s %v", k, err)
		}
	case MetaReviewTheme:
		if v != ReviewThemeDark && v != ReviewThemeLight {
			return Errorf(ErrInvalidMetadata, "metadata %s must be %q or %q", k, ReviewThemeDark, ReviewThemeLight)
		}
	default:
		return Errorf(ErrInvalidMetadata, "unknown server metadata key %q", k)
	}
	return nil
}

// ParseKeepVersions takes a number without sign or leading zeros.
func ParseKeepVersions(v string) (int, error) {
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > MaxKeepVersions || strconv.Itoa(n) != v {
		return 0, fmt.Errorf("must be a whole number from 1 to %d", MaxKeepVersions)
	}
	return n, nil
}

func ValidateMetadataKey(k string) error {
	if !metaKeyRe.MatchString(k) {
		return Errorf(ErrInvalidMetadata, "metadata key %q must match %s", k, metaKeyRe.String())
	}
	return nil
}

// ParseVisibility: empty means Public.
func ParseVisibility(s string) (Visibility, error) {
	switch Visibility(s) {
	case "", Public:
		return Public, nil
	case Unlisted, Members, Private:
		return Visibility(s), nil
	}
	return "", Errorf(ErrInvalidArgument, "visibility must be %q, %q, %q or %q%s", Public, Unlisted, Members, Private, VisibilityHint(s))
}

// VisibilityHint points words like "internal" at Members; "" for any other word.
func VisibilityHint(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "hidden", "internal", "secret", "restricted", "protected", "team":
		return fmt.Sprintf("; %q is not one: did you mean %q? It serves the page only to people who sign in to this "+
			"instance and to holders of a share link", s, Members)
	}
	return ""
}

// ValidateName allows one line of valid UTF-8 without control or bidi characters.
func ValidateName(s string) error { return validateText("name", s, NameMaxBytes, false) }

// ValidateDescription allows newline and tab.
func ValidateDescription(s string) error {
	return validateText("description", s, DescriptionMaxBytes, true)
}

func ValidateLabel(s string) error { return validateText("label", s, LabelMaxBytes, false) }

// validateText rejects characters that change how surrounding output reads:
// C0/C1 controls, DEL and bidi embedding, override and isolate controls.
func validateText(field, s string, maxBytes int, multiline bool) error {
	if len(s) > maxBytes {
		return Errorf(ErrInvalidArgument, "%s is longer than %d bytes", field, maxBytes)
	}
	if !utf8.ValidString(s) {
		return Errorf(ErrInvalidArgument, "%s is not valid UTF-8", field)
	}
	for _, r := range s {
		if multiline && (r == '\n' || r == '\t') {
			continue
		}
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return Errorf(ErrInvalidArgument, "%s contains the control character U+%04X", field, r)
		}
	}
	return nil
}

// ContentTypeMaxLen caps a content type, which is replayed as a header.
const ContentTypeMaxLen = 255

// ValidateContentType: empty is fine, the type is derived.
func ValidateContentType(ct string) error {
	if ct == "" {
		return nil
	}
	if len(ct) > ContentTypeMaxLen || !printableASCII(ct) {
		return Errorf(ErrInvalidArgument, "content type must be at most %d printable ASCII bytes", ContentTypeMaxLen)
	}
	if _, _, err := mime.ParseMediaType(ct); err != nil {
		return Errorf(ErrInvalidArgument, "content type %q is not a media type", ct)
	}
	return nil
}

func printableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// HostLabel: version 0 is the published one.
func HostLabel(slug string, version int) string {
	if version == 0 {
		return slug
	}
	return slug + VersionSeparator + strconv.Itoa(version)
}
