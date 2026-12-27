package certs

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/caddyserver/certmagic"
	"github.com/libdns/bunny"
	"github.com/libdns/cloudflare"
	"github.com/libdns/desec"
	"github.com/libdns/digitalocean"
	"github.com/libdns/duckdns"
	"github.com/libdns/gandi"
	"github.com/libdns/hetzner/v2"
	"github.com/libdns/ionos"
	"github.com/libdns/libdns"
	"github.com/libdns/namecheap"
	"github.com/libdns/ovh"
	"github.com/libdns/porkbun"
	"github.com/libdns/rfc2136"
	"github.com/libdns/route53"
	"github.com/libdns/vultr/v2"
	"github.com/miekg/dns"

	"github.com/PeterBooker/kazari/internal/instrument"
)

// DNSProviders are the values of tls.dns_provider: the providers NewDNSProvider builds, and SelfProvider.
var DNSProviders = []string{
	"cloudflare", "route53", "hetzner", "digitalocean", "gandi", "ovh", "namecheap", "duckdns",
	"rfc2136", "porkbun", "vultr", "desec", "bunny", "ionos", SelfProvider,
}

// DNSConfig names a DNS provider and holds its credentials. APIToken is:
//
//   - cloudflare: an API token with Zone.DNS:Edit.
//   - hetzner: a Hetzner Console (Cloud API) token with read & write access
//     to the project that holds the zone.
//   - route53: "ACCESS_KEY_ID:SECRET_ACCESS_KEY", or empty for the AWS
//     default credential chain.
//   - digitalocean: a personal access token with write scope.
//   - gandi: a personal access token with the "see and renew domains" and
//     "manage domain name technical configurations" permissions.
//   - ovh: "APPLICATION_KEY:APPLICATION_SECRET:CONSUMER_KEY"; Endpoint is
//     ovh-eu (default), ovh-ca or ovh-us.
//   - namecheap: the API key; User is the API user and ClientIP the
//     allow-listed address, discovered when empty.
//   - duckdns: the account token.
//   - rfc2136: the TSIG key, "[ALGORITHM:]KEY_NAME:SECRET", hmac-sha256 when
//     the algorithm is left out; Endpoint is the server that accepts updates,
//     "host" or "host:port".
//   - porkbun: "API_KEY:SECRET_API_KEY".
//   - vultr: an API key.
//   - desec: a token.
//   - bunny: the account's API key.
//   - ionos: the API key, "PREFIX.SECRET".
type DNSConfig struct {
	Provider string
	APIToken string
	Endpoint string
	User     string
	ClientIP string
}

// A DNSFieldError is a DNSConfig field its provider needs and lacks or cannot read. Field is its key
// under tls.dns, so the configuration's validation reports it against that key.
type DNSFieldError struct {
	Provider string
	Field    string
	// Problem is "" when the field is missing, else what it must be.
	Problem string
}

func (e *DNSFieldError) Error() string {
	field := strings.ReplaceAll(e.Field, "_", " ")
	if e.Problem == "" {
		return fmt.Sprintf("certs: dns provider %s: %s is required", e.Provider, field)
	}
	return fmt.Sprintf("certs: dns provider %s: %s %s", e.Provider, field, e.Problem)
}

// NewDNSProvider builds the provider without contacting it, so a configuration's validation can call it.
// The error joins a DNSFieldError for each key that is missing or malformed.
func NewDNSProvider(c DNSConfig) (certmagic.DNSProvider, error) {
	name := strings.ToLower(strings.TrimSpace(c.Provider))
	switch {
	case name == SelfProvider:
		return nil, errors.New("certs: dns provider self answers the challenge itself and has no API: use a Responder")
	case !slices.Contains(DNSProviders, name):
		return nil, fmt.Errorf("certs: unknown dns provider %q (supported: %s)", c.Provider, strings.Join(DNSProviders, ", "))
	}
	var errs []error
	missing := func(field string) { errs = append(errs, &DNSFieldError{Provider: name, Field: field}) }
	malformed := func(field, problem string) {
		errs = append(errs, &DNSFieldError{Provider: name, Field: field, Problem: problem})
	}
	if c.APIToken == "" && name != "route53" {
		missing("api_token")
	}
	if c.User == "" && name == "namecheap" {
		missing("user")
	}
	if c.Endpoint == "" && name == "rfc2136" {
		missing("endpoint")
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	var p certmagic.DNSProvider
	switch name {
	case "cloudflare":
		p = &cloudflare.Provider{APIToken: c.APIToken}
	case "hetzner":
		p = &hetzner.Provider{APIToken: c.APIToken}
	case "route53":
		r := &route53.Provider{}
		if c.APIToken != "" {
			parts, ok := splitToken(c.APIToken, 2)
			if !ok {
				malformed("api_token", "must be empty or ACCESS_KEY_ID:SECRET_ACCESS_KEY")
				break
			}
			r.AccessKeyId, r.SecretAccessKey = parts[0], parts[1]
		}
		p = r
	case "digitalocean":
		p = &digitalocean.Provider{APIToken: c.APIToken}
	case "gandi":
		p = &gandi.Provider{BearerToken: c.APIToken}
	case "ovh":
		parts, ok := splitToken(c.APIToken, 3)
		if !ok {
			malformed("api_token", "must be APPLICATION_KEY:APPLICATION_SECRET:CONSUMER_KEY")
			break
		}
		endpoint := c.Endpoint
		if endpoint == "" {
			endpoint = "ovh-eu"
		}
		p = &ovh.Provider{Endpoint: endpoint, ApplicationKey: parts[0], ApplicationSecret: parts[1], ConsumerKey: parts[2]}
	case "namecheap":
		p = &namecheap.Provider{APIKey: c.APIToken, User: c.User, ClientIP: c.ClientIP}
	case "duckdns":
		p = newOneByName(redactErrors{&duckdns.Provider{APIToken: c.APIToken}, c.APIToken})
	case "rfc2136":
		server, err := rfc2136Server(c.Endpoint)
		if err != "" {
			malformed("endpoint", err)
		}
		key, err := parseTSIG(c.APIToken)
		if err != "" {
			malformed("api_token", err)
			break
		}
		key.Server = server
		p = key
	case "porkbun":
		parts, ok := splitToken(c.APIToken, 2)
		if !ok {
			malformed("api_token", "must be API_KEY:SECRET_API_KEY")
			break
		}
		p = newOneByName(newContextBound(&porkbun.Provider{APIKey: parts[0], APISecretKey: parts[1]}))
	case "vultr":
		p = &vultr.Provider{APIToken: c.APIToken}
	case "desec":
		p = &desec.Provider{Token: c.APIToken}
	case "bunny":
		p = &bunny.Provider{AccessKey: c.APIToken}
	case "ionos":
		p = newOneByName(&ionos.Provider{AuthAPIToken: c.APIToken})
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return p, nil
}

// splitToken splits a token of n parts joined by colons, none empty or holding spaces.
func splitToken(token string, n int) ([]string, bool) {
	parts := strings.Split(token, ":")
	if len(parts) != n || slices.Contains(parts, "") || strings.ContainsFunc(token, unicode.IsSpace) {
		return nil, false
	}
	return parts, true
}

// tsigAlgorithms are the TSIG algorithms of BIND's tsig-keygen, which names them without the trailing dot.
var tsigAlgorithms = map[string]string{
	"hmac-sha1":   dns.HmacSHA1,
	"hmac-sha224": dns.HmacSHA224,
	"hmac-sha256": dns.HmacSHA256,
	"hmac-sha384": dns.HmacSHA384,
	"hmac-sha512": dns.HmacSHA512,
}

// parseTSIG reads [ALGORITHM:]KEY_NAME:SECRET; the problem it returns never quotes the token, which is a secret.
func parseTSIG(token string) (*rfc2136.Provider, string) {
	const form = "must be [ALGORITHM:]KEY_NAME:SECRET"
	parts, ok := splitToken(token, 3)
	if !ok {
		two, ok := splitToken(token, 2)
		if !ok {
			return nil, form
		}
		parts = append([]string{"hmac-sha256"}, two...)
	}
	alg, ok := tsigAlgorithms[strings.TrimSuffix(strings.ToLower(parts[0]), ".")]
	switch {
	case !ok:
		return nil, "names an algorithm Kazari does not support: use hmac-sha256, hmac-sha512, hmac-sha384, hmac-sha224 or hmac-sha1"
	case !isHostname(strings.TrimSuffix(parts[1], ".")):
		return nil, "has a key name that is not a domain name"
	}
	if _, err := base64.StdEncoding.DecodeString(parts[2]); err != nil {
		return nil, "has a secret that is not base64, as tsig-keygen writes it"
	}
	return &rfc2136.Provider{KeyAlg: alg, KeyName: parts[1], Key: parts[2]}, ""
}

// rfc2136Server adds port 53 to a host without one; the problem it returns is "" when the endpoint is valid.
func rfc2136Server(endpoint string) (string, string) {
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil {
		host, port = strings.TrimSuffix(strings.TrimPrefix(endpoint, "["), "]"), "53"
	}
	if net.ParseIP(host) == nil && !isHostname(strings.TrimSuffix(host, ".")) || !validPort(port) {
		return "", "must be host or host:port"
	}
	return net.JoinHostPort(host, port), ""
}

func isHostname(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for label := range strings.SplitSeq(s, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return false
			}
		}
	}
	return true
}

func validPort(s string) bool {
	n, err := strconv.ParseUint(s, 10, 16)
	return err == nil && n > 0
}

// redactErrors keeps a provider's credential out of its errors, which reach the log, OTLP
// and kazari check: duckdns puts its token in the query string and quotes the URL on failure.
type redactErrors struct {
	certmagic.DNSProvider
	secret string
}

func (r redactErrors) AppendRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	out, err := r.DNSProvider.AppendRecords(ctx, zone, recs)
	return out, r.clean(err)
}

func (r redactErrors) DeleteRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	out, err := r.DNSProvider.DeleteRecords(ctx, zone, recs)
	return out, r.clean(err)
}

func (r redactErrors) clean(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.NewReplacer(r.secret, instrument.Redacted, url.QueryEscape(r.secret), instrument.Redacted).Replace(err.Error())
	return &redactedError{msg: msg, err: err}
}

// redactedError has Is and no Unwrap: CertMagic stops retrying on
// context.Canceled, but nothing may reach the original error's text.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Is(target error) bool { return errors.Is(e.err, target) }
