package certs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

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
	"go.uber.org/zap"
)

func TestNewDNSProvider(t *testing.T) {
	tests := []struct {
		name    string
		cfg     DNSConfig
		ok      func(p any) bool
		wantErr string
	}{
		{name: "cloudflare", cfg: DNSConfig{Provider: "cloudflare", APIToken: "cf-token"}, ok: func(p any) bool {
			c, ok := p.(*cloudflare.Provider)
			return ok && c.APIToken == "cf-token"
		}},
		{name: "case insensitive", cfg: DNSConfig{Provider: " Cloudflare ", APIToken: "x"}, ok: func(p any) bool {
			_, ok := p.(*cloudflare.Provider)
			return ok
		}},
		{name: "hetzner", cfg: DNSConfig{Provider: "hetzner", APIToken: "hz-token"}, ok: func(p any) bool {
			h, ok := p.(*hetzner.Provider)
			return ok && h.AuthAPIToken == "hz-token"
		}},
		{name: "route53 default chain", cfg: DNSConfig{Provider: "route53"}, ok: func(p any) bool {
			r, ok := p.(*route53.Provider)
			return ok && r.AccessKeyId == "" && r.SecretAccessKey == ""
		}},
		{name: "route53 static keys", cfg: DNSConfig{Provider: "route53", APIToken: "AKID:secret"}, ok: func(p any) bool {
			r, ok := p.(*route53.Provider)
			return ok && r.AccessKeyId == "AKID" && r.SecretAccessKey == "secret"
		}},
		{name: "digitalocean", cfg: DNSConfig{Provider: "digitalocean", APIToken: "do-token"}, ok: func(p any) bool {
			d, ok := p.(*digitalocean.Provider)
			return ok && d.APIToken == "do-token"
		}},
		{name: "gandi", cfg: DNSConfig{Provider: "gandi", APIToken: "pat"}, ok: func(p any) bool {
			g, ok := p.(*gandi.Provider)
			return ok && g.BearerToken == "pat"
		}},
		{name: "ovh default endpoint", cfg: DNSConfig{Provider: "ovh", APIToken: "ak:as:ck"}, ok: func(p any) bool {
			o, ok := p.(*ovh.Provider)
			return ok && o.Endpoint == "ovh-eu" && o.ApplicationKey == "ak" && o.ApplicationSecret == "as" && o.ConsumerKey == "ck"
		}},
		{name: "ovh endpoint", cfg: DNSConfig{Provider: "ovh", APIToken: "ak:as:ck", Endpoint: "ovh-ca"}, ok: func(p any) bool {
			o, ok := p.(*ovh.Provider)
			return ok && o.Endpoint == "ovh-ca"
		}},
		{name: "namecheap", cfg: DNSConfig{Provider: "namecheap", APIToken: "key", User: "ann", ClientIP: "203.0.113.5"}, ok: func(p any) bool {
			n, ok := p.(*namecheap.Provider)
			return ok && n.APIKey == "key" && n.User == "ann" && n.ClientIP == "203.0.113.5"
		}},
		{name: "duckdns", cfg: DNSConfig{Provider: "duckdns", APIToken: "duck"}, ok: func(p any) bool {
			o, ok := p.(*oneByName)
			if !ok {
				return false
			}
			r, ok := o.DNSProvider.(redactErrors)
			if !ok {
				return false
			}
			d, ok := r.DNSProvider.(*duckdns.Provider)
			return ok && d.APIToken == "duck" && r.secret == "duck"
		}},
		{name: "rfc2136", cfg: DNSConfig{Provider: "rfc2136", APIToken: "kazari:c2VjcmV0", Endpoint: "ns1.example.com"}, ok: func(p any) bool {
			r, ok := p.(*rfc2136.Provider)
			return ok && r.KeyName == "kazari" && r.KeyAlg == "hmac-sha256." && r.Key == "c2VjcmV0" && r.Server == "ns1.example.com:53"
		}},
		{name: "rfc2136 algorithm and port", cfg: DNSConfig{Provider: "rfc2136", APIToken: "HMAC-SHA512:kazari.:c2VjcmV0", Endpoint: "192.0.2.1:5353"}, ok: func(p any) bool {
			r, ok := p.(*rfc2136.Provider)
			return ok && r.KeyName == "kazari." && r.KeyAlg == "hmac-sha512." && r.Server == "192.0.2.1:5353"
		}},
		{name: "rfc2136 algorithm with a dot", cfg: DNSConfig{Provider: "rfc2136", APIToken: "hmac-sha256.:kazari:c2VjcmV0", Endpoint: "ns1.example.com."}, ok: func(p any) bool {
			r, ok := p.(*rfc2136.Provider)
			return ok && r.KeyAlg == "hmac-sha256." && r.Server == "ns1.example.com.:53"
		}},
		{name: "rfc2136 bare ipv6", cfg: DNSConfig{Provider: "rfc2136", APIToken: "k:c2VjcmV0", Endpoint: "2001:db8::1"}, ok: func(p any) bool {
			r, ok := p.(*rfc2136.Provider)
			return ok && r.Server == "[2001:db8::1]:53"
		}},
		{name: "rfc2136 ipv6", cfg: DNSConfig{Provider: "rfc2136", APIToken: "k:c2VjcmV0", Endpoint: "[2001:db8::1]"}, ok: func(p any) bool {
			r, ok := p.(*rfc2136.Provider)
			return ok && r.Server == "[2001:db8::1]:53"
		}},
		{name: "porkbun", cfg: DNSConfig{Provider: "porkbun", APIToken: "pk1_a:sk1_b"}, ok: func(p any) bool {
			o, ok := p.(*oneByName)
			if !ok {
				return false
			}
			b, ok := o.DNSProvider.(contextBound)
			if !ok {
				return false
			}
			r, ok := b.DNSProvider.(*porkbun.Provider)
			return ok && r.APIKey == "pk1_a" && r.APISecretKey == "sk1_b"
		}},
		{name: "vultr", cfg: DNSConfig{Provider: "vultr", APIToken: "vk"}, ok: func(p any) bool {
			r, ok := p.(*vultr.Provider)
			return ok && r.APIToken == "vk"
		}},
		{name: "desec", cfg: DNSConfig{Provider: "desec", APIToken: "dt"}, ok: func(p any) bool {
			r, ok := p.(*desec.Provider)
			return ok && r.Token == "dt"
		}},
		{name: "bunny", cfg: DNSConfig{Provider: "bunny", APIToken: "bk"}, ok: func(p any) bool {
			r, ok := p.(*bunny.Provider)
			return ok && r.AccessKey == "bk" && !r.Debug
		}},
		{name: "ionos", cfg: DNSConfig{Provider: "ionos", APIToken: "prefix.secret"}, ok: func(p any) bool {
			o, ok := p.(*oneByName)
			if !ok {
				return false
			}
			r, ok := o.DNSProvider.(*ionos.Provider)
			return ok && r.AuthAPIToken == "prefix.secret"
		}},
		{name: "route53 bad token", cfg: DNSConfig{Provider: "route53", APIToken: "nocolon"}, wantErr: "ACCESS_KEY_ID:SECRET_ACCESS_KEY"},
		{name: "ovh bad token", cfg: DNSConfig{Provider: "ovh", APIToken: "ak:as"}, wantErr: "APPLICATION_KEY:APPLICATION_SECRET:CONSUMER_KEY"},
		{name: "namecheap no user", cfg: DNSConfig{Provider: "namecheap", APIToken: "key"}, wantErr: "user is required"},
		{name: "cloudflare no token", cfg: DNSConfig{Provider: "cloudflare"}, wantErr: "api token is required"},
		{name: "hetzner no token", cfg: DNSConfig{Provider: "hetzner"}, wantErr: "api token is required"},
		{name: "gandi no token", cfg: DNSConfig{Provider: "gandi"}, wantErr: "api token is required"},
		{name: "rfc2136 no endpoint", cfg: DNSConfig{Provider: "rfc2136", APIToken: "k:c2VjcmV0"}, wantErr: "dns provider rfc2136: endpoint is required"},
		{name: "rfc2136 bad port", cfg: DNSConfig{Provider: "rfc2136", APIToken: "k:c2VjcmV0", Endpoint: "ns1.example.com:dns"}, wantErr: "endpoint must be host or host:port"},
		{name: "rfc2136 no key name", cfg: DNSConfig{Provider: "rfc2136", APIToken: "c2VjcmV0", Endpoint: "ns1"}, wantErr: "api token must be [ALGORITHM:]KEY_NAME:SECRET"},
		{name: "rfc2136 empty secret", cfg: DNSConfig{Provider: "rfc2136", APIToken: "hmac-sha256:k:", Endpoint: "ns1"}, wantErr: "api token must be [ALGORITHM:]KEY_NAME:SECRET"},
		{name: "rfc2136 md5", cfg: DNSConfig{Provider: "rfc2136", APIToken: "hmac-md5:k:c2VjcmV0", Endpoint: "ns1"}, wantErr: "api token names an algorithm Kazari does not support"},
		{name: "rfc2136 secret not base64", cfg: DNSConfig{Provider: "rfc2136", APIToken: "k:not-base64!", Endpoint: "ns1"}, wantErr: "secret that is not base64"},
		{name: "rfc2136 two ports", cfg: DNSConfig{Provider: "rfc2136", APIToken: "k:c2VjcmV0", Endpoint: "ns1.example.com:53:53"}, wantErr: "endpoint must be host or host:port"},
		{name: "rfc2136 endpoint space", cfg: DNSConfig{Provider: "rfc2136", APIToken: "k:c2VjcmV0", Endpoint: " ns1.example.com"}, wantErr: "endpoint must be host or host:port"},
		{name: "rfc2136 endpoint trailing space", cfg: DNSConfig{Provider: "rfc2136", APIToken: "k:c2VjcmV0", Endpoint: "ns1.example.com:53 "}, wantErr: "endpoint must be host or host:port"},
		{name: "rfc2136 token space", cfg: DNSConfig{Provider: "rfc2136", APIToken: "k:c2VjcmV0 ", Endpoint: "ns1"}, wantErr: "api token must be [ALGORITHM:]KEY_NAME:SECRET"},
		{name: "rfc2136 bad key name", cfg: DNSConfig{Provider: "rfc2136", APIToken: "a..b:c2VjcmV0", Endpoint: "ns1"}, wantErr: "key name that is not a domain name"},
		{name: "rfc2136 nothing", cfg: DNSConfig{Provider: "rfc2136"}, wantErr: "api token is required\ncerts: dns provider rfc2136: endpoint is required"},
		{name: "rfc2136 both malformed", cfg: DNSConfig{Provider: "rfc2136", APIToken: "k", Endpoint: "a:b:c"}, wantErr: "endpoint must be host or host:port\ncerts: dns provider rfc2136: api token must be"},
		{name: "namecheap nothing", cfg: DNSConfig{Provider: "namecheap"}, wantErr: "api token is required\ncerts: dns provider namecheap: user is required"},
		{name: "porkbun space", cfg: DNSConfig{Provider: "porkbun", APIToken: "pk1_a: sk1_b"}, wantErr: "api token must be API_KEY:SECRET_API_KEY"},
		{name: "porkbun one key", cfg: DNSConfig{Provider: "porkbun", APIToken: "pk1_a"}, wantErr: "api token must be API_KEY:SECRET_API_KEY"},
		{name: "vultr no token", cfg: DNSConfig{Provider: "vultr"}, wantErr: "dns provider vultr: api token is required"},
		{name: "desec no token", cfg: DNSConfig{Provider: "desec"}, wantErr: "dns provider desec: api token is required"},
		{name: "bunny no token", cfg: DNSConfig{Provider: "bunny"}, wantErr: "dns provider bunny: api token is required"},
		{name: "ionos no token", cfg: DNSConfig{Provider: "ionos"}, wantErr: "dns provider ionos: api token is required"},
		{name: "unknown", cfg: DNSConfig{Provider: "godaddy", APIToken: "x"}, wantErr: "supported: cloudflare, route53, hetzner, digitalocean, gandi, ovh, namecheap, duckdns, rfc2136, porkbun, vultr, desec, bunny, ionos, self"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := NewDNSProvider(tt.cfg)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !tt.ok(p) {
				t.Errorf("NewDNSProvider(%+v) = %#v", tt.cfg, p)
			}
		})
	}
}

// A token is a secret, so no part of it may reach an error, which is logged and shown by kazari check.
func TestNewDNSProviderKeepsTheTokenOut(t *testing.T) {
	for _, c := range []DNSConfig{
		{Provider: "rfc2136", APIToken: "c2VjcmV0:k:hmac-sha256", Endpoint: "ns1"},
		{Provider: "rfc2136", APIToken: "hmac-sha256:sekrit..name:c2VjcmV0", Endpoint: "ns1"},
		{Provider: "rfc2136", APIToken: "hmac-sha256:k:sekrit!", Endpoint: "ns1"},
		{Provider: "porkbun", APIToken: "pk1_sekrit:sk1_sekrit:x"},
		{Provider: "ovh", APIToken: "ak_sekrit:as_sekrit"},
		{Provider: "route53", APIToken: "akid_sekrit"},
	} {
		_, err := NewDNSProvider(c)
		if err == nil {
			t.Errorf("NewDNSProvider(%+v) = nil error, want one", c)
			continue
		}
		msg := strings.ToLower(err.Error())
		for part := range strings.SplitSeq(strings.ToLower(c.APIToken), ":") {
			if strings.Contains(part, "sekrit") || strings.Contains(part, "c2vjcmv0") {
				if strings.Contains(msg, part) {
					t.Errorf("NewDNSProvider(%+v) = %q, which quotes the token part %q", c, err, part)
				}
			}
		}
	}
}

// Each provider is a row of the table in docs/certificates.md and has its advice in tokenPermissions.
func TestDNSProvidersDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../docs/certificates.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range DNSProviders {
		if !strings.Contains(string(doc), "| `"+p+"` ") {
			t.Errorf("docs/certificates.md has no row for provider %q in its table", p)
		}
		if _, ok := tokenPermissions[p]; !ok && p != SelfProvider {
			t.Errorf("tokenPermissions has no entry for provider %q", p)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// stubDuckDNS answers the duckdns client, which uses http.DefaultClient against a fixed host.
func stubDuckDNS(t *testing.T, f roundTripFunc) {
	t.Helper()
	old := http.DefaultClient.Transport
	http.DefaultClient.Transport = f
	t.Cleanup(func() { http.DefaultClient.Transport = old })
}

func TestDuckDNSErrorsOmitToken(t *testing.T) {
	const (
		plain   = "dummy-token-000000000000000000000000" // 36 characters, as the client requires
		escaped = "dummy+token/00000000000000000000000/" // differs from its query-escaped form
		short   = "dummy-token-of-the-wrong-length"
	)
	koReply := func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("KO"))}, nil
	}
	refused := func(*http.Request) (*http.Response, error) { return nil, errors.New("stub: connection refused") }
	tests := []struct {
		name, token, reason string
		reply               roundTripFunc
	}{
		{"KO reply", plain, "got (KO)", koReply},
		{"transport error", plain, "stub: connection refused", refused},
		{"escaped token, KO reply", escaped, "got (KO)", koReply},
		{"escaped token, transport error", escaped, "stub: connection refused", refused},
		{"wrong length", short, "36 characters", koReply},
	}
	rec := libdns.TXT{Name: "_acme-challenge", Text: "value", TTL: time.Minute}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubDuckDNS(t, tt.reply)
			p, err := NewDNSProvider(DNSConfig{Provider: "duckdns", APIToken: tt.token})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			_, appendErr := p.AppendRecords(ctx, "kz.duckdns.org.", []libdns.Record{rec})
			_, deleteErr := p.DeleteRecords(ctx, "kz.duckdns.org.", []libdns.Record{rec})
			checkErr := CheckDNSProvider(ctx, p, "kz.duckdns.org.", "kz.duckdns.org")

			h := &recordHandler{}
			(&ACME{}).certEvents(slog.New(h), "duckdns")(ctx, "cert_failed", map[string]any{"identifier": "kz.duckdns.org", "error": appendErr})
			newZapLogger(slog.New(h)).Error("could not get certificate from issuer", zap.Error(fmt.Errorf("solving: %w", appendErr)))

			texts := map[string]string{"append": fmt.Sprint(appendErr), "delete": fmt.Sprint(deleteErr), "check": fmt.Sprint(checkErr)}
			for _, r := range h.all() {
				r.Attrs(func(a slog.Attr) bool {
					texts[r.Message+" "+a.Key] = a.Value.String()
					return true
				})
			}
			for where, text := range texts {
				if strings.Contains(text, tt.token) || strings.Contains(text, url.QueryEscape(tt.token)) {
					t.Errorf("%s carries the token: %s", where, text)
				}
			}
			if appendErr == nil || !strings.Contains(appendErr.Error(), tt.reason) {
				t.Errorf("append error = %v, want the reason %q", appendErr, tt.reason)
			}
			if deleteErr == nil || !strings.Contains(deleteErr.Error(), tt.reason) {
				t.Errorf("delete error = %v, want the reason %q", deleteErr, tt.reason)
			}
			if raw, ok := errors.AsType[*url.Error](appendErr); ok {
				t.Errorf("the original error is reachable: %v", raw)
			}
		})
	}
}

// CertMagic stops retrying on context.Canceled, so the error must still match it.
func TestDuckDNSErrorKeepsCancellation(t *testing.T) {
	stubDuckDNS(t, func(*http.Request) (*http.Response, error) { return nil, context.Canceled })
	p, err := NewDNSProvider(DNSConfig{Provider: "duckdns", APIToken: "dummy-token-000000000000000000000000"})
	if err != nil {
		t.Fatal(err)
	}
	rec := libdns.TXT{Name: "_acme-challenge", Text: "value", TTL: time.Minute}
	if _, err := p.AppendRecords(context.Background(), "kz.duckdns.org.", []libdns.Record{rec}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
