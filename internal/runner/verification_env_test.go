package runner

import (
	"os"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/verification"
)

func TestBashVerificationSetupDoesNotConsumeAttemptTimeout(t *testing.T) {
	r, repo, _ := podmanFixture(t, `
case "$3" in
info) sleep 0.4; printf '{"host":{"security":{"rootless":true}}}';;
ps) ;;
run) cat >/dev/null; sleep 0.85; printf 'ok\n';;
esac
`)
	dep := stagingDeployment(t, repo)
	if err := repo.Queries.UpdateDeploymentStatus(
		t.Context(),
		db.UpdateDeploymentStatusParams{ID: dep.ID, Status: "running"},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		t.Context(),
		`UPDATE deployment_steps SET timeout_seconds = 1 WHERE deployment_id = ?`,
		dep.ID,
	); err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CreateDeploymentVerification(
		t.Context(),
		db.CreateDeploymentVerificationParams{
			DeploymentID:   dep.ID,
			Type:           string(verification.Bash),
			StepIndex:      0,
			TimeoutSeconds: 1,
		},
	); err != nil {
		t.Fatal(err)
	}
	err := r.verifyDeployment(
		t.Context(),
		t.Context(),
		dep.ID,
		nil,
		nil,
		artifactStage{},
	)
	if err != nil {
		t.Fatalf("verifyDeployment with slow setup failed: %v", err)
	}
	check, err := repo.Queries.GetDeploymentVerification(t.Context(), dep.ID)
	if err != nil || check.Status != "succeeded" {
		t.Fatalf("verification status = %+v, %v; want succeeded", check, err)
	}
}

func TestVerificationRejectsExplicitStartupVariables(t *testing.T) {
	for _, name := range []string{"BASH_ENV", "ENV", "SHELLOPTS", "BASHOPTS",
		"CDPATH", "GLOBIGNORE", "PS4", "LD_PRELOAD", "LD_LIBRARY_PATH",
		"GCONV_PATH", "GLIBC_TUNABLES", "PATH"} {
		t.Run(name, func(t *testing.T) {
			r, repo, trace := podmanFixture(t, `
case "$3" in
info) printf '{"host":{"security":{"rootless":true}}}';;
ps) ;;
run) printf 'started' > "$PODMAN_TRACE";;
esac
`)
			err := r.runStepAttempt(t.Context(), localStepAttempt{
				step: deploymentStep{
					ContainerImage: "example.com/worker:1",
					VariableNames:  []string{name},
				},
				logWriter: attemptLogWriter(t, r, repo, 1),
				environment: map[string]string{
					name: "untrusted",
				},
				verification: true,
			})
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatal(
					"verification accepted an explicitly selected startup variable",
				)
			}
			if _, err := os.Stat(trace); !os.IsNotExist(err) {
				t.Fatal("verification started with an unsafe variable")
			}
		})
	}
}
