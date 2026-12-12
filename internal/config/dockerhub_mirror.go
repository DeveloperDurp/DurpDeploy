package config

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

const dockerHubPrefix = "docker.io/"

var (
	mirrorHostPattern = regexp.MustCompile(
		`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`,
	)
	mirrorSegmentPattern = regexp.MustCompile(
		`^[a-z0-9]+(?:[._-][a-z0-9]+)*$`,
	)
)

// ValidateDockerHubMirror verifies an optional Docker Hub pull-through mirror
// host and optional repository prefix, such as harbor.durp.info/dockerhub.
func ValidateDockerHubMirror(raw string) error {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, "/")
	if !validMirrorHostPort(parts[0]) {
		return errors.New(
			"DURPDEPLOY_DOCKERHUB_MIRROR must be a registry host with optional prefix",
		)
	}
	for _, segment := range parts[1:] {
		if !mirrorSegmentPattern.MatchString(segment) {
			return errors.New(
				"DURPDEPLOY_DOCKERHUB_MIRROR contains an invalid prefix path",
			)
		}
	}
	return nil
}

func validMirrorHostPort(hostPort string) bool {
	if hostPort == "" || strings.Contains(hostPort, "..") {
		return false
	}
	host, port, hasPort := strings.Cut(hostPort, ":")
	if hasPort {
		if port == "" || port[0] < '1' || port[0] > '9' ||
			strings.Trim(port, "0123456789") != "" {
			return false
		}
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return false
		}
	}
	if !mirrorHostPattern.MatchString(host) ||
		strings.Contains(host, ".-") ||
		strings.Contains(host, "-.") {
		return false
	}
	return host == "localhost" || hasPort || strings.Contains(host, ".")
}

// DockerHubImage rewrites an application-owned docker.io image reference
// through mirror while preserving its path and pinned digest.
func DockerHubImage(defaultImage, mirror string) string {
	if mirror == "" ||
		!strings.HasPrefix(defaultImage, dockerHubPrefix) ||
		ValidateDockerHubMirror(mirror) != nil {
		return defaultImage
	}
	return mirror + "/" + strings.TrimPrefix(defaultImage, dockerHubPrefix)
}
