package app_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/certs"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/upload"
)

// The sections config keeps for itself repeat the enforcing packages' defaults; each copy is checked here.
func TestConfigDefaultsMatch(t *testing.T) {
	c := config.Default()
	for _, tt := range []struct {
		name      string
		got, want int64
	}{
		{"limits.max_version_bytes", int64(c.Limits.MaxVersionBytes), artifact.DefaultMaxVersionBytes},
		{"limits.max_file_bytes", int64(c.Limits.MaxFileBytes), artifact.DefaultMaxFileBytes},
		{"limits.max_files", int64(c.Limits.MaxFiles), artifact.DefaultMaxFiles},
		{"limits.max_chunk_bytes", int64(c.Limits.MaxChunkBytes), artifact.DefaultMaxChunkBytes},
		{"limits.metadata_max_pairs", int64(c.Limits.MetadataMaxPairs), artifact.DefaultMaxPairs},
		{"limits.upload_ttl", dur(c.Limits.UploadTTL.Std()), dur(upload.DefaultTTL)},
		{"limits.max_open_uploads", int64(c.Limits.MaxOpenUploads), upload.DefaultMaxOpenPerOwner},
		{"serve.share_link_max_ttl", dur(c.Serve.ShareLinkMaxTTL.Std()), dur(artifact.DefaultMaxShareLinkTTL)},
		{"auth.tokens.access_ttl", dur(c.Auth.Tokens.AccessTTL.Std()), dur(oauth.DefaultAccessTTL)},
		{"auth.tokens.refresh_ttl", dur(c.Auth.Tokens.RefreshTTL.Std()), dur(oauth.DefaultRefreshTTL)},
	} {
		if tt.got != tt.want {
			t.Errorf("config.Default() %s = %d, want the enforcing package's %d", tt.name, tt.got, tt.want)
		}
	}
}

func dur(d time.Duration) int64 { return int64(d) }

func TestDNSProvidersMatch(t *testing.T) {
	if diff := cmp.Diff(certs.DNSProviders, config.DNSProviders); diff != "" {
		t.Errorf("config.DNSProviders differs from certs.DNSProviders (-certs +config):\n%s", diff)
	}
}
