package app_test

import (
	"testing"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/config"
)

// config is a leaf package, so it repeats the bound of kazari.keep_versions
// that lifecycle.keep_versions shares.
func TestMaxKeepVersionsMatches(t *testing.T) {
	if config.MaxKeepVersions != artifact.MaxKeepVersions {
		t.Errorf("config.MaxKeepVersions = %d, want artifact.MaxKeepVersions %d", config.MaxKeepVersions, artifact.MaxKeepVersions)
	}
}
