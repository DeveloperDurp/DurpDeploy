package config

import "testing"

func TestValidateDockerHubMirror(t *testing.T) {
	valid := []string{
		"",
		"harbor.durp.info/dockerhub",
		"mirror.example.com",
		"registry.example.com:5000/proxy/dockerhub",
		"localhost:5000",
		"localhost/dockerhub",
		"127.0.0.1:5000/cache",
	}
	for _, input := range valid {
		if err := ValidateDockerHubMirror(input); err != nil {
			t.Errorf("ValidateDockerHubMirror(%q) = %v, want nil", input, err)
		}
	}
	invalid := []string{
		"https://harbor.durp.info/dockerhub",
		"harbor.durp.info/dockerhub/",
		"/harbor.durp.info/dockerhub",
		"harbor.durp.info//dockerhub",
		"harbor.durp.info/dockerhub@sha256:deadbeef",
		"harbor.durp.info/dockerhub:tag",
		"harbor.durp.info:0/dockerhub",
		"harbor.durp.info:05000/dockerhub",
		"harbor.durp.info:+5000/dockerhub",
		"harbor.durp.info:65536/dockerhub",
		"harbor.durp.info:abc/dockerhub",
		"harbor..durp.info/dockerhub",
		"harbor.durp.info/UPPER",
		"harbor.durp.info/space name",
		"-harbor.durp.info/dockerhub",
		"dockerhub",
	}
	for _, input := range invalid {
		if err := ValidateDockerHubMirror(input); err == nil {
			t.Errorf("ValidateDockerHubMirror(%q) = nil, want error", input)
		}
	}
}

func TestDockerHubImage(t *testing.T) {
	const pinned = "docker.io/library/alpine@sha256:" +
		"ce64758a109eb420d874a118f87920e625e12d3634e03b4a5573fd9f6e5d3507"
	if got := DockerHubImage(pinned, ""); got != pinned {
		t.Fatalf("empty mirror = %q, want %q", got, pinned)
	}
	const want = "harbor.durp.info/dockerhub/library/alpine@sha256:" +
		"ce64758a109eb420d874a118f87920e625e12d3634e03b4a5573fd9f6e5d3507"
	if got := DockerHubImage(pinned, "harbor.durp.info/dockerhub"); got != want {
		t.Fatalf("mirrored image = %q, want %q", got, want)
	}
	if got := DockerHubImage(pinned, "https://bad"); got != pinned {
		t.Fatalf("invalid mirror = %q, want %q", got, pinned)
	}
	const nonHub = "ghcr.io/developerdurp/durpdeploy:latest"
	if got := DockerHubImage(nonHub, "harbor.durp.info/dockerhub"); got != nonHub {
		t.Fatalf("non-dockerhub image = %q, want %q", got, nonHub)
	}
}
