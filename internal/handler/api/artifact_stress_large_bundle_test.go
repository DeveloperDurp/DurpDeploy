//go:build e2e && artifactstress

package api_test

import "testing"

func TestArtifactLargeTerraformBundleE2E(t *testing.T) {
	artifactGateLargeReview(t, true)
}
