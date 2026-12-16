package cicontract

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStockClusterCleanup(t *testing.T) {
	sleep := fixtureCommand(t, "sleep", "exit 0")
	kind := fixtureCommand(t, "kind", `
set -eu
[ "$*" = "delete cluster --name dd-stock-test --kubeconfig test.conf" ]
echo delete >> "$STATE"
if [ "$FAULT" = transient ] && [ "$(wc -l < "$STATE")" = 1 ]; then exit 1; fi
[ "$FAULT" != permanent ]
`)
	engine := fixtureCommand(t, "engine", `
set -eu
[ "$*" = "ps -aq --filter label=io.x-k8s.kind.cluster=dd-stock-test" ]
case "$FAULT" in
  inspect) exit 1 ;;
  leftover) echo node ;;
esac
`)
	for _, tc := range []struct {
		fault    string
		attempts int
		success  bool
	}{
		{"none", 1, true}, {"transient", 2, true},
		{"permanent", 3, false}, {"inspect", 3, false}, {"leftover", 3, false},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "attempts")
			cmd := exec.Command("bash", "../../scripts/argocd_stock_cleanup.sh",
				filepath.Join(kind, "kind"), "dd-stock-test", "test.conf")
			cmd.Env = append(os.Environ(), "PATH="+sleep+":"+os.Getenv("PATH"),
				"KIND_EXPERIMENTAL_PROVIDER="+filepath.Join(engine, "engine"),
				"STATE="+state, "FAULT="+tc.fault)
			output, err := cmd.CombinedOutput()
			if (err == nil) != tc.success {
				t.Fatalf("cleanup: %v: %s", err, output)
			}
			calls, err := os.ReadFile(state)
			want := strings.Repeat("delete\n", tc.attempts)
			if err != nil || string(calls) != want {
				t.Fatalf("unexpected cleanup attempts: %q, %v", calls, err)
			}
		})
	}
}
