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

	"github.com/caddyserver/certmagic"
	"github.com/libdns/bunny"
	"github.com/libdns/cloudflare"
	"github.com/libdns/desec"
	"github.com/libdns/digitalocean"
	"github.com/libdns/duckdns"
	"github.com/libdns/gandi"
	"github.com/libdns/hetzner"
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
//   - hetzner: a Hetzner DNS API token.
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
//   - rfc2136: the TSIG key as nsupdate -y takes it, "[ALGORITHM:]KEY_NAME:SECRET",
//     hmac-sha256 when the algorithm is left out; Endpoint is the server that
//     accepts updates, "host" or "host:port".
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
func NewDNSProvider(c DNSConfig) (certmagic.DNSProvider, error) {
	name := strings.ToLower(strings.TrimSpace(c.Provider))
	missing := func(field string) error { return &DNSFieldError{Provider: name, Field: field} }
	malformed := func(problem string) error {
		return &DNSFieldError{Provider: name, Field: "api_token", Problem: problem}
	}
	if c.APIToken == "" && name != "route53" && name != SelfProvider && slices.Contains(DNSProviders, name) {
		return nil, missing("api_token")
	}
	switch name {
	case "cloudflare":
		return &cloudflare.Provider{APIToken: c.APIToken}, nil
	case "hetzner":
		return &hetzner.Provider{AuthAPIToken: c.APIToken}, nil
	case "route53":
		p := &route53.Provider{}
		if c.APIToken != "" {
			id, secret, ok := strings.Cut(c.APIToken, ":")
			if !ok || id == "" || secret == "" {
				return nil, malformed("must be empty or ACCESS_KEY_ID:SECRET_ACCESS_KEY")
			}
			p.AccessKeyId, p.SecretAccessKey = id, secret
		}
		return p, nil
	case "digitalocean":
		return &digitalocean.Provider{APIToken: c.APIToken}, nil
	case "gandi":
		return &gandi.Provider{BearerToken: c.APIToken}, nil
	case "ovh":
		parts := strings.Split(c.APIToken, ":")
		if len(parts) != 3 || slices.Contains(parts, "") {
			return nil, malformed("must be APPLICATION_KEY:APPLICATION_SECRET:CONSUMER_KEY")
		}
		endpoint := c.Endpoint
		if endpoint == "" {
			endpoint = "ovh-eu"
		}
		return &ovh.Provider{Endpoint: endpoint, ApplicationKey: parts[0], ApplicationSecret: parts[1], ConsumerKey: parts[2]}, nil
	case "namecheap":
		if c.User == "" {
			return nil, missing("user")
		}
		return &namecheap.Provider{APIKey: c.APIToken, User: c.User, ClientIP: c.ClientIP}, nil
	case "duckdns":
		return redactErrors{&duckdns.Provider{APIToken: c.APIToken}, c.APIToken}, nil
	case "rfc2136":
		return newRFC2136(c)
	case "porkbun":
		parts := strings.Split(c.APIToken, ":")
		if len(parts) != 2 || slices.Contains(parts, "") {
			return nil, malformed("must be API_KEY:SECRET_API_KEY")
		}
		return &porkbun.Provider{APIKey: parts[0], APISecretKey: parts[1]}, nil
	case "vultr":
		return &vultr.Provider{APIToken: c.APIToken}, nil
	case "desec":
		return &desec.Provider{Token: c.APIToken}, nil
	case "bunny":
		return &bunny.Provider{AccessKey: c.APIToken}, nil
	case "ionos":
		return &ionos.Provider{AuthAPIToken: c.APIToken}, nil
	case SelfProvider:
		return nil, errors.New("certs: dns provider self answers the challenge itself and has no API: use a Responder")
	}
	return nil, fmt.Errorf("certs: unknown dns provider %q (supported: %s)", c.Provider, strings.Join(DNSProviders, ", "))
}

// tsigAlgorithms are the TSIG algorithms of BIND's tsig-keygen, which names them without the trailing dot.
var tsigAlgorithms = map[string]string{
	"hmac-sha1":   dns.HmacSHA1,
	"hmac-sha224": dns.HmacSHA224,
	"hmac-sha256": dns.HmacSHA256,
	"hmac-sha384": dns.HmacSHA384,
	"hmac-sha512": dns.HmacSHA512,
}

func newRFC2136(c DNSConfig) (certmagic.DNSProvider, error) {
	const form = "must be [ALGORITHM:]KEY_NAME:SECRET, as nsupdate -y takes it"
	bad := func(problem string) error {
		return &DNSFieldError{Provider: "rfc2136", Field: "api_token", Problem: problem}
	}
	if c.Endpoint == "" {
		return nil, &DNSFieldError{Provider: "rfc2136", Field: "endpoint"}
	}
	server := c.Endpoint
	if _, _, err := net.SplitHostPort(server); err != nil {
		server = net.JoinHostPort(strings.Trim(server, "[]"), "53")
	}
	if host, port, err := net.SplitHostPort(server); err != nil || host == "" || !validPort(port) {
		return nil, &DNSFieldError{Provider: "rfc2136", Field: "endpoint", Problem: "must be host or host:port"}
	}
	parts := strings.Split(c.APIToken, ":")
	alg := "hmac-sha256"
	switch len(parts) {
	case 2:
	case 3:
		alg, parts = strings.ToLower(parts[0]), parts[1:]
	default:
		return nil, bad(form)
	}
	if slices.Contains(parts, "") {
		return nil, bad(form)
	}
	fqdnAlg, ok := tsigAlgorithms[alg]
	if !ok {
		return nil, bad(fmt.Sprintf("names algorithm %q: use hmac-sha256, hmac-sha512, hmac-sha384, hmac-sha224 or hmac-sha1", alg))
	}
	if _, err := base64.StdEncoding.DecodeString(parts[1]); err != nil {
		return nil, bad("has a secret that is not base64, as tsig-keygen writes it")
	}
	return &rfc2136.Provider{KeyName: parts[0], KeyAlg: fqdnAlg, Key: parts[1], Server: server}, nil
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
