package oauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// parseDocument validates a metadata document fetched from id.
func parseDocument(id string, body []byte) (*Client, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, errors.New("metadata document is not a JSON object")
	}
	var m clientMetadata
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("decode metadata document: %w", err)
	}
	if m.ClientID != id {
		return nil, fmt.Errorf("%w: %q does not equal its URL", errClientIDMismatch, m.ClientID)
	}
	// A document is public, so a secret in it is no secret.
	for _, f := range []string{"client_secret", "client_secret_expires_at"} {
		if _, ok := fields[f]; ok {
			return nil, fmt.Errorf("metadata document must not contain %s", f)
		}
	}
	if code, desc := m.validate(); code != "" {
		return nil, fmt.Errorf("metadata document: %s", desc)
	}
	return &Client{ID: id, Name: strings.TrimSpace(m.ClientName), RedirectURIs: m.RedirectURIs}, nil
}

// cacheLifetime reads Cache-Control's max-age less Age, as a private cache
// would (RFC 9111 section 4.2), within cimdMinAge and cimdMaxAge. Expires is
// not read, which the draft allows.
func cacheLifetime(h http.Header) time.Duration {
	age := cimdDefaultAge
	for d := range strings.SplitSeq(strings.Join(h.Values("Cache-Control"), ","), ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(d), "=")
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "no-store", "no-cache":
			return cimdMinAge
		case "max-age":
			secs, ok := deltaSeconds(strings.Trim(strings.TrimSpace(value), `"`))
			if !ok {
				return cimdMinAge
			}
			if used, ok := deltaSeconds(strings.TrimSpace(h.Get("Age"))); ok {
				secs -= used
			}
			age = time.Duration(secs) * time.Second
		}
	}
	return min(max(age, cimdMinAge), cimdMaxAge)
}

// deltaSeconds parses RFC 9111's delta-seconds, capped at 2^31 as section 1.2.2 says.
func deltaSeconds(s string) (int64, bool) {
	const limit = 1 << 31
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n > limit {
		return limit, true
	}
	return n, true
}
