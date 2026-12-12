//go:build e2e

package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestNativePodmanAttachmentE2E(t *testing.T) {
	if os.Getenv("DURPDEPLOY_CONTAINER_RUNTIME") != "podman" ||
		os.Getenv("DURPDEPLOY_CONTAINER_URL") == "" {
		t.Skip("requires a configured Podman Unix socket")
	}
	p, err := newContainerEndpoint()
	if err != nil || p.podmanAPI == nil {
		t.Fatalf("Podman API unavailable: %v", err)
	}
	dir, err := os.MkdirTemp("/tmp", "dd-#?%")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(dir) })
	t.Chdir(dir)
	t.Setenv("TMPDIR", ".")
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled=%t", cancelled), func(t *testing.T) {
			var token [12]byte
			if _, err := rand.Read(token[:]); err != nil {
				t.Fatal(err)
			}
			name := fmt.Sprintf("durpdeploy-attach-test-%x", token)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(
					context.Background(),
					10*time.Second,
				)
				defer cancel()
				output, err := p.removeContainer(ctx, name)
				if err != nil {
					t.Fatalf("remove test container: %s: %v", output, err)
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			helperImage := p.dockerHubImage(artifactHelperImage)
			create := []string{
				"create",
				"--pull=never",
				"--name=" + name,
				"--network=none",
				"--read-only",
				"--cap-drop=ALL",
				"--security-opt=no-new-privileges",
				"--user=65534:65534",
				"--pids-limit=16",
				"--memory=64m",
				"--interactive",
				"--log-driver=none",
				"--entrypoint=/bin/sh",
				helperImage,
				"-s",
			}
			// The runner resolves cold images before submitting create.
			if !p.hasImage(ctx, helperImage) {
				if err := p.command(ctx, "pull", "--quiet", helperImage).
					Run(); err != nil {
					t.Fatal(err)
				}
			}
			var report bytes.Buffer
			if _, err := p.runSocketCreate(
				ctx,
				create,
				nil,
				&report,
				&report,
			); err != nil {
				t.Fatalf(
					"create isolated fixture: %s: %v",
					report.String(),
					err,
				)
			}
			if !cancelled {
				var output bytes.Buffer
				if err := p.startAttached(
					ctx,
					name,
					"echo line; echo error >&2; exit 17\n",
					&output,
				); err != nil {
					t.Fatal(err)
				}
				if got := output.String(); got != "line\nerror\n" {
					t.Fatalf("unexpected output %q", got)
				}
				if err := p.checkPodmanExit(
					ctx,
					name,
				); err == nil ||
					!strings.Contains(err.Error(), "17") {
					t.Fatalf("missing exit status: %v", err)
				}
				return
			}
			reader, writer := io.Pipe()
			defer func() { _ = reader.Close() }()
			done := make(chan error, 1)
			go func() {
				err := p.startAttached(
					ctx,
					name,
					"echo ready; sleep 30\n",
					writer,
				)
				_ = writer.CloseWithError(err)
				done <- err
			}()
			var ready [6]byte
			if _, err := io.ReadFull(
				reader,
				ready[:],
			); err != nil ||
				string(ready[:]) != "ready\n" {
				t.Fatalf("workload did not start: %q: %v", ready, err)
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation result: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("cancelled attach still running")
			}
		})
	}
}
