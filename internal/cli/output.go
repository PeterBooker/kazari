package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/bytesize"
	"github.com/PeterBooker/kazari/internal/clix"
	"github.com/PeterBooker/kazari/internal/units"
)

func fmtTimePtr(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return clix.FmtTime(*t)
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func fmtQuota(used, quota int64) string {
	if quota <= 0 {
		return bytesize.Format(used) + " used (no quota)"
	}
	return fmt.Sprintf("%s of %s used", bytesize.Format(used), bytesize.Format(quota))
}

func parseSize(s string) (int64, error) {
	b, err := units.ParseBytes(s)
	return int64(b), err
}

func shortHash(h string) string {
	algo, sum, ok := strings.Cut(h, ":")
	if !ok {
		algo, sum = "", h
	}
	if len(sum) > 12 {
		sum = sum[:12]
	}
	if algo == "" {
		return sum
	}
	return algo + ":" + sum
}

func artifactState(a *artifact.View) string {
	switch {
	case a.PurgedAt != nil:
		return "purged"
	case a.DeletedAt != nil:
		return "deleted"
	case a.UnpublishedAt != nil || a.Visibility == "unpublished":
		return "unpublished"
	case a.StaleAt != nil:
		return "stale"
	default:
		return "live"
	}
}
