//go:build e2e && (packagebrowser || agentbrowser)

package api_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type packageBrowser struct {
	wire      *packageBrowserWire
	session   string
	contextID string
}

func packageBrowserEndpoint(t *testing.T) string {
	t.Helper()
	var command *exec.Cmd
	var stop func(context.Context)
	native := os.Getenv("DURPDEPLOY_TEST_BROWSER_EXECUTABLE") != ""
	if native {
		// Keep the supervisor alive to handle EOF if the test group is killed.
		command = exec.Command("setsid", "bash",
			"../../../scripts/ci_browser_shard.sh", "--private")
		stdin, err := command.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stop = func(context.Context) { _ = stdin.Close() }
	} else {
		command, stop = containerBrowserCommand(t)
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		stop(ctx)
		select {
		case err := <-done:
			if native && err != nil {
				t.Errorf("stop private test browser: %v", err)
			}
		case <-ctx.Done():
			_ = command.Process.Kill()
			t.Error("test browser client did not exit")
		}
	})
	return waitForPackageBrowser(t, stderr)
}

func containerBrowserCommand(t *testing.T) (*exec.Cmd, func(context.Context)) {
	t.Helper()
	kind := os.Getenv("DURPDEPLOY_CONTAINER_RUNTIME")
	if kind == "" {
		kind = "docker"
		if _, err := exec.LookPath("podman"); err == nil {
			kind = "podman"
		}
	}
	name := "package-browser-" + uuid.NewString()
	command := exec.CommandContext(
		t.Context(),
		kind,
		"run",
		"--rm",
		"--pull=missing",
		"--name="+name,
		"--network=host",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		"--shm-size=256m",
		"--entrypoint=/bin/bash",
		e2ePlaywrightImage(),
		"-lc",
		"exec /ms-playwright/chromium-*/chrome-linux*/chrome --headless --no-sandbox --disable-dev-shm-usage --remote-debugging-address=127.0.0.1 --remote-debugging-port=0 --user-data-dir=/tmp/package-browser about:blank",
	)
	return command, func(ctx context.Context) {
		if output, err := exec.CommandContext(ctx, kind, "rm", "--force", name).
			CombinedOutput(); err != nil {
			t.Errorf("remove test browser: %v: %s", err, output)
		}
	}
}

func e2ePlaywrightImage() string {
	if image := os.Getenv("DURPDEPLOY_E2E_PLAYWRIGHT_IMAGE"); image != "" {
		return image
	}
	prefix := strings.TrimRight(os.Getenv("DURPDEPLOY_MCR_MIRROR"), "/")
	if prefix == "" {
		prefix = "mcr.microsoft.com"
	}
	return prefix + "/playwright:v1.66.0-resolute"
}

func waitForPackageBrowser(t *testing.T, stderr io.Reader) string {
	t.Helper()
	ready := make(chan string, 1)
	startupError := make(chan error, 1)
	startupLog := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stderr)
		var diagnostics string
		started := false
		for scanner.Scan() {
			diagnostics += scanner.Text() + "\n"
			if len(diagnostics) > 8192 {
				diagnostics = diagnostics[len(diagnostics)-8192:]
			}
			select {
			case <-startupLog:
			default:
			}
			startupLog <- diagnostics
			if endpoint, ok := strings.CutPrefix(
				scanner.Text(),
				"DevTools listening on ",
			); ok && !started {
				ready <- endpoint
				started = true
			}
		}
		if !started {
			startupError <- fmt.Errorf(
				"Chromium exited before readiness: %v\n%s",
				scanner.Err(), diagnostics,
			)
		}
	}()
	var endpoint string
	select {
	case endpoint = <-ready:
	case err := <-startupError:
		t.Fatal(err)
	case <-time.After(time.Minute):
		select {
		case diagnostics := <-startupLog:
			t.Log(diagnostics)
		default:
		}
		t.Fatal("Chromium did not expose its test endpoint")
	}
	return endpoint
}

// Tests that change browser-wide settings request their own process.
// HTTPS certificate overrides affect the process, so keep those browsers private.
func startLivePackageBrowser(t *testing.T, base string) *packageBrowser {
	t.Helper()
	if strings.HasPrefix(strings.ToLower(base), "https://") {
		return privateHTTPSContext(t, packageBrowserEndpoint(t))
	}
	return startPackageBrowser(t)
}

func privateHTTPSContext(t *testing.T, endpoint string) *packageBrowser {
	t.Helper()
	b := newPackageBrowserContext(t, endpoint)
	b.call(t, "Security.setIgnoreCertificateErrors",
		map[string]bool{"ignore": true}, &struct{}{})
	return b
}

func startPackageBrowser(t *testing.T, privateProcess ...bool) *packageBrowser {
	t.Helper()
	endpoint := os.Getenv("DURPDEPLOY_TEST_BROWSER_ENDPOINT")
	if len(privateProcess) != 0 && privateProcess[0] {
		endpoint = ""
	}
	if endpoint == "" {
		endpoint = packageBrowserEndpoint(t)
	}
	return newPackageBrowserContext(t, endpoint)
}

func newPackageBrowserContext(t *testing.T, endpoint string) *packageBrowser {
	t.Helper()
	wire, err := connectPackageBrowser(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { wire.connection.Close() })
	var isolated struct {
		ID string `json:"browserContextId"`
	}
	if err := wire.call("Target.createBrowserContext", "",
		map[string]bool{"disposeOnDetach": true}, &isolated); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := wire.call("Target.disposeBrowserContext", "",
			map[string]string{"browserContextId": isolated.ID},
			&struct{}{}); err != nil {
			t.Errorf("dispose test browser context: %v", err)
		}
	})
	var created struct {
		Target string `json:"targetId"`
	}
	if err := wire.call(
		"Target.createTarget",
		"",
		map[string]string{
			"url":              "about:blank",
			"browserContextId": isolated.ID,
		},
		&created,
	); err != nil {
		t.Fatal(err)
	}
	var attached struct {
		Session string `json:"sessionId"`
	}
	if err := wire.call(
		"Target.attachToTarget",
		"",
		map[string]any{"targetId": created.Target, "flatten": true},
		&attached,
	); err != nil {
		t.Fatal(err)
	}
	browser := &packageBrowser{
		wire:      wire,
		session:   attached.Session,
		contextID: isolated.ID,
	}
	browser.call(t, "Page.enable", struct{}{}, &struct{}{})
	browser.call(t, "Network.enable", struct{}{}, &struct{}{})
	return browser
}

func (b *packageBrowser) call(
	t *testing.T,
	method string,
	parameters, result any,
) {
	t.Helper()
	if err := b.wire.call(method, b.session, parameters, result); err != nil {
		t.Fatalf("browser %s: %v", method, err)
	}
}

func (b *packageBrowser) evaluate(
	t *testing.T,
	expression string,
) json.RawMessage {
	t.Helper()
	var result struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception json.RawMessage `json:"exceptionDetails"`
	}
	b.call(
		t,
		"Runtime.evaluate",
		map[string]any{
			"expression":    expression,
			"awaitPromise":  true,
			"returnByValue": true,
		},
		&result,
	)
	if len(result.Exception) != 0 {
		t.Fatalf("browser evaluation failed: %s", result.Exception)
	}
	return result.Result.Value
}

func (b *packageBrowser) wait(t *testing.T, predicate string) {
	t.Helper()
	b.waitFor(t, predicate, 15*time.Second)
}

func (b *packageBrowser) waitFor(
	t *testing.T,
	predicate string,
	timeout time.Duration,
) {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		var result struct {
			Result struct {
				Value json.RawMessage `json:"value"`
			} `json:"result"`
			Exception json.RawMessage `json:"exceptionDetails"`
		}
		err := b.wire.call("Runtime.evaluate", b.session, map[string]any{
			// A new document can expose its URL before its DOM is parsed.
			"expression": fmt.Sprintf(
				"document.readyState !== 'loading' && Boolean(%s)", predicate,
			),
			"returnByValue": true,
		}, &result)
		// A navigation destroys promises tied to the old document. Poll from
		// the driver instead, allowing only that transient context failure.
		if err != nil &&
			!strings.Contains(
				err.Error(),
				"Inspected target navigated or closed",
			) {
			t.Fatal(err)
		}
		if err == nil {
			if len(result.Exception) != 0 {
				t.Fatalf(
					"browser predicate evaluation failed: %s",
					result.Exception,
				)
			}
			if string(result.Result.Value) == "true" {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("browser condition timed out: %s", predicate)
}

func browserScreenshotsEnabled() bool {
	return os.Getenv("DURPDEPLOY_TEST_BROWSER_SCREENSHOTS") != "off"
}

func (b *packageBrowser) screenshot(t *testing.T, name string) {
	t.Helper()
	if browserScreenshotsEnabled() {
		b.fullScreenshot(t, name)
	}
}

func (b *packageBrowser) fullScreenshot(t *testing.T, name string) {
	t.Helper()
	b.evaluate(t, `(async () => {
		const frame = () => new Promise(requestAnimationFrame);
		const settle = async () => { await frame(); await frame(); };
		let timeout;
		try {
			return await Promise.race([
				(async () => {
					await document.fonts.ready;
					for (let y = 0; y < document.documentElement.scrollHeight; y += innerHeight) {
						window.scrollTo({top: y, left: 0, behavior: 'instant'});
						await settle();
					}
					window.scrollTo({top: 0, left: 0, behavior: 'instant'});
					let previous = '';
					for (;;) {
						await settle();
						const size = JSON.stringify([
							document.documentElement.scrollWidth,
							document.documentElement.scrollHeight,
							innerWidth, innerHeight, scrollX, scrollY
						]);
						const images = [...document.images].every(image =>
							!image.getClientRects().length || image.complete);
						const animations = document.getAnimations().every(animation =>
							animation.effect?.getTiming().iterations === Infinity ||
							(!animation.pending && animation.playState !== 'running'));
						if (images && animations && document.fonts.status === 'loaded' &&
							!document.querySelector('.htmx-settling') &&
							size === previous && scrollY === 0) return true;
						previous = size;
					}
				})(),
				new Promise((_, reject) => {
					timeout = setTimeout(() => reject(new Error(
						'Screenshot rendering did not settle')), 15000);
				})
			]);
		} finally {
			clearTimeout(timeout);
		}
	})()`)
	directory := os.Getenv("DURPDEPLOY_PACKAGE_UI_EVIDENCE")
	if directory == "" {
		directory = t.TempDir()
	}
	var clip struct {
		X, Y, Width, Height, Scale float64
	}
	if err := json.Unmarshal(
		b.evaluate(
			t,
			`({x: 0, y: 0, width: innerWidth, height: document.querySelector('dialog[open]') ? innerHeight : Math.max(innerHeight, document.documentElement.scrollHeight), scale: 1})`,
		),
		&clip,
	); err != nil {
		t.Fatal(err)
	}
	if err := b.writeScreenshot(directory, name, map[string]any{
		"format":                "png",
		"captureBeyondViewport": true,
		"clip": map[string]float64{
			"x":      clip.X,
			"y":      clip.Y,
			"width":  clip.Width,
			"height": clip.Height,
			"scale":  clip.Scale,
		},
	}); err != nil {
		t.Fatal(err)
	}
}

func (b *packageBrowser) writeScreenshot(
	directory, name string, parameters map[string]any,
) error {
	return b.writeScreenshotWithTimeout(
		directory, name, 30*time.Second, parameters,
	)
}

func (b *packageBrowser) writeScreenshotWithTimeout(
	directory, name string, timeout time.Duration, parameters map[string]any,
) error {
	var result struct {
		Data string `json:"data"`
	}
	if err := b.wire.callWithTimeout(
		"Page.captureScreenshot", b.session, timeout, parameters, &result,
	); err != nil {
		return err
	}
	image, err := base64.StdEncoding.DecodeString(result.Data)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, name+".png"), image, 0600)
}
