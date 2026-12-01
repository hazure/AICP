package version_test

import (
	"testing"

	"github.com/hazure/aicp/internal/version"
)

func TestCurrentReturnsPopulatedMetadata(t *testing.T) {
	info := version.Current()
	if info.Version == "" || info.BuildNumber == "" || info.GoVersion == "" || info.OS == "" || info.Arch == "" {
		t.Fatalf("expected non-empty version metadata, got %+v", info)
	}
}
