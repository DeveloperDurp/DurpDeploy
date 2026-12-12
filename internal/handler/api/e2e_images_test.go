//go:build e2e

package api_test

import (
	"os"

	"durpdeploy/internal/config"
)

func e2eDockerHubImage(envVar, defaultImage string) string {
	if image := os.Getenv(envVar); image != "" {
		return image
	}
	return config.DockerHubImage(
		defaultImage,
		os.Getenv("DURPDEPLOY_DOCKERHUB_MIRROR"),
	)
}

func e2eBashImage() string {
	return e2eDockerHubImage(
		"DURPDEPLOY_E2E_BASH_IMAGE",
		"docker.io/library/bash:5.2",
	)
}

func e2ePythonImage() string {
	return e2eDockerHubImage(
		"DURPDEPLOY_E2E_PYTHON_IMAGE",
		"docker.io/library/python:3.12-slim",
	)
}

func e2eTerraformImage() string {
	return e2eDockerHubImage(
		"DURPDEPLOY_E2E_TERRAFORM_IMAGE",
		"docker.io/hashicorp/terraform:1.13.5",
	)
}

func e2eCaddyImage() string {
	return e2eDockerHubImage(
		"DURPDEPLOY_E2E_CADDY_IMAGE",
		"docker.io/library/caddy:2-alpine",
	)
}
