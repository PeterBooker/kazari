package certs

import "github.com/miekg/dns"

const MaxAnswerBytes = maxAnswerBytes

func (r *Responder) Answer(req *dns.Msg) (*dns.Msg, bool) { return r.answer(req) }
