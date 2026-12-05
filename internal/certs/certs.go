// Package certs provides TLS certificate sources: self-signed, files, and ACME DNS-01.
package certs

import (
	"context"
	"crypto/tls"
	"time"
)

type Source interface {
	GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error)
	Run(ctx context.Context) error
	// NotAfter is the earliest expiry of the certificates served; zero before there is one.
	NotAfter() time.Time
}

func TLSConfig(s Source) *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: s.GetCertificate,
		NextProtos:     []string{"h2", "http/1.1"},
	}
}
