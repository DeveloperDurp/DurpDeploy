package artifact

import (
	"errors"
	"io/fs"
	"strings"
)

var ErrGateConfig = errors.New("invalid artifact approval configuration")

// ValidateGateConfig parses the paths relative to DURPDEPLOY_STAGE_DIR.
func ValidateGateConfig(
	target, network, artifactPath, reviewPath, format string,
	skipWhenNoChanges bool,
) error {
	if !validGateNetwork(network) {
		return ErrGateConfig
	}
	if target == "agent" &&
		(network == "bridge" || artifactPath != "" || skipWhenNoChanges) {
		return ErrGateConfig
	}
	if artifactPath == "" {
		if reviewPath != "" || format != "" || skipWhenNoChanges {
			return ErrGateConfig
		}
		return nil
	}
	if !validGatePath(artifactPath) || !validGatePath(reviewPath) ||
		artifactPath == reviewPath {
		return ErrGateConfig
	}
	if !validGateFormat(format, skipWhenNoChanges) {
		return ErrGateConfig
	}
	return nil
}

func validGateNetwork(network string) bool {
	return network == "" || network == "none" || network == "bridge"
}

func validGateFormat(format string, skipWhenNoChanges bool) bool {
	if format != "summary" && format != "terraform" {
		return false
	}
	return !skipWhenNoChanges || format == "terraform"
}

func validGatePath(path string) bool {
	return len(path) <= 128 && fs.ValidPath(path) && path != "." &&
		!strings.ContainsAny(path, "\\\x00")
}

// GateReview deliberately exposes counts only, never names, values or outputs.
type GateReview struct {
	Create int64 `json:"create"`
	Update int64 `json:"update"`
	Delete int64 `json:"delete"`
	Read   int64 `json:"read"`
}
