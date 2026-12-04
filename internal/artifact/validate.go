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
	// ReviewSuffix ends the label of a review host, which serves a version
	// with the comment layer: <slug>--review.<base> for the published
	// version and <slug>--v<N>--review.<base> for one.
	ReviewSuffix = "--review"
	// HostLabelMax is the longest label DNS carries.
	HostLabelMax = 63
	// ReservedDir is the top-level directory the server answers on every
	// artifact host (sign-in, share links); no file may live under it.
	ReservedDir = ".kazari"

	// Bytes of UTF-8, kept short because every listing returns them.
	NameMaxBytes        = 256
	DescriptionMaxBytes = 4096
	LabelMaxBytes       = 256

	// FileChargeBytes is what one file of one version adds to its owner's
	// usage on top of its content, about the database page its row and index
	// entry take. Without it empty files and carried rows would cost nothing.
	FileChargeBytes = 4096
	// MaxListedFiles bounds one page of ListFiles.
	MaxListedFiles = 5000
)

var (
	slugRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	metaKeyRe = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)
)

// ValidateSlug allows lower-case letters, digits and single hyphens ("--"
// marks version hosts), 3 to 63 characters, and no reserved slug. The error
// suggests a slug made from the one given, when one can be.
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

// SuggestSlug makes a valid slug from s: lower case, with runs of other
// characters as single hyphens, cut to SlugMaxLen. It is "" when nothing
// valid remains, and never s itself.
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
// confuse the serving path, and paths under ReservedDir. Leading slashes are
// dropped: "/index.html" is the file at the root, as a browser reads it.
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

// ValidateMetadata checks every pair and the count; maxPairs <= 0 means
// DefaultMaxPairs.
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

// ValidateMetadataPair checks one pair; "kazari." keys must be known, with
// valid values.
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
	default:
		return Errorf(ErrInvalidMetadata, "unknown server metadata key %q", k)
	}
	return nil
}

// ParseKeepVersions reads how many versions to keep: a whole number from 1
// to MaxKeepVersions, written without a sign or leading zeros.
func ParseKeepVersions(v string) (int, error) {
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > MaxKeepVersions || strconv.Itoa(n) != v {
		return 0, fmt.Errorf("must be a whole number from 1 to %d", MaxKeepVersions)
	}
	return n, nil
}

// ValidateMetadataKey checks a key alone, for list filters.
func ValidateMetadataKey(k string) error {
	if !metaKeyRe.MatchString(k) {
		return Errorf(ErrInvalidMetadata, "metadata key %q must match %s", k, metaKeyRe.String())
	}
	return nil
}

// ParseVisibility converts user input to a Visibility. Empty means Public.
func ParseVisibility(s string) (Visibility, error) {
	switch Visibility(s) {
	case "", Public:
		return Public, nil
	case Unlisted, Members:
		return Visibility(s), nil
	}
	return "", Errorf(ErrInvalidArgument, "visibility must be %q, %q or %q%s", Public, Unlisted, Members, VisibilityHint(s))
}

// VisibilityHint points a word that means "not for everyone" at Members,
// the visibility that does that; "" for any other word.
func VisibilityHint(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "private", "hidden", "internal", "secret", "restricted", "protected", "team":
		return fmt.Sprintf("; %q is not one: did you mean %q? It serves the page only to people who sign in to this "+
			"instance and to holders of a share link", s, Members)
	}
	return ""
}

// ValidateName allows one line of valid UTF-8, at most NameMaxBytes, with no
// control or bidi control characters.
func ValidateName(s string) error { return validateText("name", s, NameMaxBytes, false) }

// ValidateDescription is ValidateName with DescriptionMaxBytes, allowing
// newline and tab.
func ValidateDescription(s string) error {
	return validateText("description", s, DescriptionMaxBytes, true)
}

// ValidateLabel is ValidateName with LabelMaxBytes.
func ValidateLabel(s string) error { return validateText("label", s, LabelMaxBytes, false) }

// validateText rejects characters that change how the output around them
// reads: C0 and C1 controls, DEL, and the bidi embedding, override and
// isolate controls.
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

// ContentTypeMaxLen caps a stored content type, which is replayed as a
// response header.
const ContentTypeMaxLen = 255

// ValidateContentType requires a printable-ASCII media type, since it is
// sent as the Content-Type header. Empty is fine: the type is derived.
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

// HostLabel is the label of an artifact host: the slug, then the version
// unless it is 0, the published one, then ReviewSuffix for a review host.
func HostLabel(slug string, version int, review bool) string {
	label := slug
	if version != 0 {
		label += VersionSeparator + strconv.Itoa(version)
	}
	if review {
		label += ReviewSuffix
	}
	return label
}

// ReviewLabel is the label of the review host of a version, 0 for the
// published one, and false for a slug so long that the label would pass
// HostLabelMax: such a version has no review host.
func ReviewLabel(slug string, version int) (string, bool) {
	label := HostLabel(slug, version, true)
	return label, len(label) <= HostLabelMax
}
