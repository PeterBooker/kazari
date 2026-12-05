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

// Config is the telemetry: section of the configuration. A key left unset
// (empty, zero or null) is left to the SDK, which reads the matching OTEL_*
// variable or its own default.
type Config struct {
	ServiceName string  `yaml:"service_name"`
	Environment string  `yaml:"environment"`
	OTLP        OTLP    `yaml:"otlp"`
	Traces      Traces  `yaml:"traces"`
	Metrics     Metrics `yaml:"metrics"`
	Logs        Logs    `yaml:"logs"`
}

type OTLP struct {
	Endpoint    string         `yaml:"endpoint"`
	Protocol    string         `yaml:"protocol"`
	Headers     Headers        `yaml:"headers" secret:"true"`
	Compression string         `yaml:"compression"`
	Timeout     units.Duration `yaml:"timeout"`
	CAFile      string         `yaml:"ca_file"`
	CertFile    string         `yaml:"cert_file"`
	KeyFile     string         `yaml:"key_file"`
}

// With both ratios nil, OTEL_TRACES_SAMPLER decides when set.
type Traces struct {
	OTLP            bool     `yaml:"otlp"`
	SampleRatio     *float64 `yaml:"sample_ratio"`
	SiteSampleRatio *float64 `yaml:"site_sample_ratio"`
}

// A zero Interval leaves it to OTEL_METRIC_EXPORT_INTERVAL. Token is the
// caller's: what a scraper of the public admin host must send.
type Metrics struct {
	Prometheus bool           `yaml:"prometheus"`
	Token      string         `yaml:"token" secret:"true"`
	OTLP       bool           `yaml:"otlp"`
	Interval   units.Duration `yaml:"interval"`
}

// Level is the caller's to parse into Options.LogLevel.
type Logs struct {
	OTLP  bool   `yaml:"otlp"`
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
// check, as it owns the level names.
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
