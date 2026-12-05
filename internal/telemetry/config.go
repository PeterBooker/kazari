package telemetry

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/PeterBooker/kazari/internal/units"
)

// OpenTelemetry: traces, metrics and logs, exported over OTLP to one
// collector or vendor. Nothing is exported until an endpoint is set, here or
// in OTEL_EXPORTER_OTLP_ENDPOINT; then spans are, and metrics and logs follow
// their own otlp switch. A key set here wins over its OTEL_* variable; a key
// left unset ("", 0 or empty) is left to the SDK, which reads that variable,
// then its own default, noted after "else".
type Config struct {
	// service.name; else OTEL_SERVICE_NAME, else kazari.
	ServiceName string `yaml:"service_name"`
	// deployment.environment.name, such as production; else OTEL_RESOURCE_ATTRIBUTES.
	Environment string  `yaml:"environment"`
	OTLP        OTLP    `yaml:"otlp"`
	Traces      Traces  `yaml:"traces"`
	Metrics     Metrics `yaml:"metrics"`
	Logs        Logs    `yaml:"logs"`
}

type OTLP struct {
	// The collector's or vendor's base URL; else OTEL_EXPORTER_OTLP_ENDPOINT.
	Endpoint string `yaml:"endpoint"`
	// http/protobuf (port 4318) or grpc (port 4317); else
	// OTEL_EXPORTER_OTLP_PROTOCOL, else http/protobuf.
	Protocol string `yaml:"protocol"`
	// Sent with every export, such as authorization: "Bearer
	// ${KAZARI_OTLP_TOKEN}"; else OTEL_EXPORTER_OTLP_HEADERS.
	// KAZARI_TELEMETRY_OTLP_HEADERS takes name=value,name=value instead.
	Headers Headers `yaml:"headers" secret:"true"`
	// gzip or none; else OTEL_EXPORTER_OTLP_COMPRESSION, else none.
	Compression string `yaml:"compression"`
	// One export attempt; else OTEL_EXPORTER_OTLP_TIMEOUT, else 10s. Failed
	// exports are retried for up to 30s.
	Timeout units.Duration `yaml:"timeout"`
	// PEM roots for an https endpoint; else OTEL_EXPORTER_OTLP_CERTIFICATE,
	// else the system roots.
	CAFile string `yaml:"ca_file"`
	// The client certificate for mutual TLS, set with key_file or not at all;
	// else OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE.
	CertFile string `yaml:"cert_file"`
	// The client key for mutual TLS; else OTEL_EXPORTER_OTLP_CLIENT_KEY.
	KeyFile string `yaml:"key_file"`
}

type Traces struct {
	// Export spans when an endpoint is set.
	OTLP bool `yaml:"otlp"`
	// The share of new traces sampled on api., mcp., admin., the admin socket
	// and the account pages. With both ratios unset, OTEL_TRACES_SAMPLER
	// decides when set, else 1.0 and 0.01.
	SampleRatio *float64 `yaml:"sample_ratio"`
	// The share of new traces sampled on artifact hosts and the apex's own page.
	SiteSampleRatio *float64 `yaml:"site_sample_ratio"`
}

type Metrics struct {
	// Serve /metrics on the admin host.
	Prometheus bool `yaml:"prometheus"`
	// The bearer token a scraper sends for /metrics on the public listener; ""
	// does not serve it there.
	Token string `yaml:"token" secret:"true"`
	// Also push to the endpoint.
	OTLP bool `yaml:"otlp"`
	// Push interval, at least 5s; else OTEL_METRIC_EXPORT_INTERVAL, else 60s.
	Interval units.Duration `yaml:"interval"`
}

type Logs struct {
	// Also export log records to the endpoint; stderr is unchanged.
	OTLP bool `yaml:"otlp"`
	// The lowest level exported over OTLP; "" follows log.level.
	Level string `yaml:"level"`
}

const MinMetricsInterval = 5 * time.Second

func DefaultConfig() Config {
	return Config{
		OTLP:    OTLP{Headers: Headers{}},
		Traces:  Traces{OTLP: true},
		Metrics: Metrics{Prometheus: true},
	}
}

// Headers in the environment take the OTLP form name=value,name=value with percent-encoded values.
type Headers map[string]string

func (h *Headers) UnmarshalText(text []byte) error {
	out := Headers{}
	for pair := range strings.SplitSeq(string(text), ",") {
		if strings.TrimSpace(pair) == "" {
			continue
		}
		// The errors leave out the text, which may be a credential.
		name, value, ok := strings.Cut(pair, "=")
		if !ok {
			return errors.New("invalid headers: want name=value pairs separated by commas")
		}
		name = strings.TrimSpace(name)
		v, err := url.PathUnescape(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("invalid header %s: the value is not percent-encoded", name)
		}
		out[name] = v
	}
	*h = out
	return nil
}

// String hides the values, which are often credentials.
func (h Headers) String() string {
	names := slices.Sorted(maps.Keys(h))
	for i, n := range names {
		names[i] = n + "=***"
	}
	return strings.Join(names, ",")
}

// Validate returns every problem joined, each prefixed by its full key; a
// metrics token shorter than minTokenLen is one. Logs.Level is the caller's to
// check and parse into Options.LogLevel, as it owns the level names.
func (c Config) Validate(minTokenLen int) error {
	var errs []error
	add := func(key, msg string) { errs = append(errs, fmt.Errorf("%s: %s", key, msg)) }
	oneOf := func(key, value string, allowed ...string) {
		if !slices.Contains(allowed, value) {
			add(key, "must be one of "+strings.Join(allowed, ", "))
		}
	}
	ratio := func(key string, r *float64) {
		if r != nil && !(*r >= 0 && *r <= 1) {
			add(key, "must be between 0 and 1")
		}
	}
	if c.OTLP.Protocol != "" {
		oneOf("telemetry.otlp.protocol", c.OTLP.Protocol, ProtocolHTTP, ProtocolGRPC)
	}
	if c.OTLP.Compression != "" {
		oneOf("telemetry.otlp.compression", c.OTLP.Compression, "gzip", "none")
	}
	if c.OTLP.Endpoint != "" {
		if err := checkEndpoint(c.OTLP.Endpoint, c.OTLP.Protocol); err != nil {
			add("telemetry.otlp.endpoint", err.Error())
		}
	}
	for name, value := range c.OTLP.Headers {
		if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			add("telemetry.otlp.headers", fmt.Sprintf("%q is not a valid header name and value", name))
		}
	}
	if c.OTLP.Timeout < 0 {
		add("telemetry.otlp.timeout", "must not be negative")
	}
	if err := checkTLSFiles(c.OTLP); err != nil {
		errs = append(errs, err)
	}
	ratio("telemetry.traces.sample_ratio", c.Traces.SampleRatio)
	ratio("telemetry.traces.site_sample_ratio", c.Traces.SiteSampleRatio)
	if tok := c.Metrics.Token; tok != "" && len(tok) < minTokenLen {
		add("telemetry.metrics.token", fmt.Sprintf("must be at least %d characters; generate one with openssl rand -hex 32", minTokenLen))
	}
	if i := c.Metrics.Interval.Std(); i != 0 && i < MinMetricsInterval {
		add("telemetry.metrics.interval", "must be 0 or at least "+MinMetricsInterval.String())
	}
	return errors.Join(errs...)
}

// checkEndpoint keeps credentials out of the URL, which check, admin settings and exporter errors print.
func checkEndpoint(endpoint, protocol string) error {
	u, err := url.Parse(endpoint)
	switch {
	case err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https"):
		return errors.New("must be an absolute http or https URL")
	case u.User != nil:
		return errors.New("must not contain credentials; send them in telemetry.otlp.headers")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return errors.New("must not have a query or fragment")
	case protocol == ProtocolGRPC && strings.Trim(u.Path, "/") != "":
		return errors.New("must not have a path with protocol grpc")
	}
	return nil
}

func checkTLSFiles(o OTLP) error {
	var errs []error
	if o.CAFile != "" {
		pem, err := os.ReadFile(o.CAFile)
		if err != nil {
			errs = append(errs, fmt.Errorf("telemetry.otlp.ca_file: %w", err))
		} else if !x509.NewCertPool().AppendCertsFromPEM(pem) {
			errs = append(errs, errors.New("telemetry.otlp.ca_file: no PEM certificate found"))
		}
	}
	switch {
	case (o.CertFile == "") != (o.KeyFile == ""):
		errs = append(errs, errors.New("telemetry.otlp.cert_file: cert_file and key_file must be set together"))
	case o.CertFile != "":
		if _, err := tls.LoadX509KeyPair(o.CertFile, o.KeyFile); err != nil {
			errs = append(errs, fmt.Errorf("telemetry.otlp.cert_file: %w", err))
		}
	}
	return errors.Join(errs...)
}
