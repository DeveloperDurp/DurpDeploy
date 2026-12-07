package handler_test

import (
	"os"
	"path/filepath"
	"testing"

	"durpdeploy/internal/testutil"
)

func setupTestPodman(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "podman")
	cli := "#!/bin/sh\n" + testutil.FakePodmanStageVolume + `
case "$3" in
info) printf '{"host":{"security":{"rootless":true}}}' ;;
ps|rm|create) ;;
volume) ;;
inspect) printf 'true\n' ;;
run|start)
  for arg do case "$arg" in --detach) exit 0;; esac; done
  exec /bin/sh -s ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(
		binary,
		[]byte(cli),
		0o700,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DURPDEPLOY_CONTAINER_URL",
		"unix:///run/podman/podman.sock")
	t.Setenv("DURPDEPLOY_CONTAINER_NAMESPACE", "handler-tests")
	return binary
}
