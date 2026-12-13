package certs

import (
	"github.com/caddyserver/certmagic"
	"github.com/miekg/dns"
)

const MaxAnswerBytes = maxAnswerBytes

func (r *Responder) Answer(req *dns.Msg) (*dns.Msg, bool) { return r.answer(req) }

const MaxNameHold = maxNameHold

// OneByName wraps p as NewDNSProvider wraps the providers that keep one TXT value per name or delete by name.
func OneByName(p certmagic.DNSProvider) certmagic.DNSProvider { return newOneByName(p) }

const MaxProviderCalls = maxProviderCalls

var ErrProviderBusy = errProviderBusy

// ContextBound wraps p as NewDNSProvider wraps a provider that ignores the context.
func ContextBound(p certmagic.DNSProvider) certmagic.DNSProvider { return newContextBound(p) }

// Unwrap returns the provider NewDNSProvider wrapped.
func Unwrap(p certmagic.DNSProvider) certmagic.DNSProvider {
	for {
		switch w := p.(type) {
		case *oneByName:
			p = w.DNSProvider
		case contextBound:
			p = w.DNSProvider
		default:
			return p
		}
	}
}
