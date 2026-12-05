package app_test

import (
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/user"
)

// config is a leaf package, so it repeats the defaults and bounds of the
// packages that enforce them; each copy is checked here.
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
		{"lifecycle.default_grace", dur(c.Lifecycle.DefaultGrace.Std()), dur(artifact.DefaultGrace)},
		{"lifecycle.retention", dur(c.Lifecycle.Retention.Std()), dur(artifact.DefaultRetention)},
		{"lifecycle.tombstone", dur(c.Lifecycle.Tombstone.Std()), dur(artifact.DefaultTombstone)},
		{"max lifecycle.keep_versions", config.MaxKeepVersions, artifact.MaxKeepVersions},
		{"serve.share_link_max_ttl", dur(c.Serve.ShareLinkMaxTTL.Std()), dur(artifact.DefaultMaxShareLinkTTL)},
		{"auth.tokens.access_ttl", dur(c.Auth.Tokens.AccessTTL.Std()), dur(oauth.DefaultAccessTTL)},
		{"auth.tokens.refresh_ttl", dur(c.Auth.Tokens.RefreshTTL.Std()), dur(oauth.DefaultRefreshTTL)},
		{"auth.local.min_password_length", int64(c.Auth.Local.MinPasswordLength), user.DefaultMinPasswordLength},
		{"auth.local.invite_ttl", dur(c.Auth.Local.InviteTTL.Std()), dur(user.DefaultInviteTTL)},
		{"auth.local.reset_ttl", dur(c.Auth.Local.ResetTTL.Std()), dur(user.DefaultResetTTL)},
		{"review.max_open_threads", int64(c.Review.MaxOpenThreads), review.DefaultMaxOpenThreads},
		{"review.max_comments", int64(c.Review.MaxComments), review.DefaultMaxComments},
		{"review.max_body", int64(c.Review.MaxBody), review.DefaultMaxBody},
		{"review.guest_comments_per_day", int64(c.Review.GuestCommentsPerDay), review.DefaultGuestCommentsPerDay},
		{"review.claim_ttl", dur(c.Review.ClaimTTL.Std()), dur(review.DefaultClaimTTL)},
	} {
		if tt.got != tt.want {
			t.Errorf("config.Default() %s = %d, want the enforcing package's %d", tt.name, tt.got, tt.want)
		}
	}
}

func dur(d time.Duration) int64 { return int64(d) }
