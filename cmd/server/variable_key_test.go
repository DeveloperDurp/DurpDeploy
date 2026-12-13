package main

import (
	"database/sql"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/secret"
)

func runSecretKeyCLI(
	t *testing.T,
	f serverStateKeyFixture,
	args []string,
) (int, string, string) {
	t.Helper()
	var seq int
	var database, dsn string
	if err := f.repo.DB.QueryRowContext(
		t.Context(),
		"PRAGMA database_list",
	).Scan(&seq, &database, &dsn); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DURPDEPLOY_DB", dsn)
	t.Setenv(
		secret.KeyEnvVar,
		base64.StdEncoding.EncodeToString(make([]byte, 32)),
	)

	origStdout, origStderr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		t.Fatal(err)
	}
	defer func() {
		os.Stdout = origStdout
		os.Stderr = origStderr
	}()

	os.Stdout = outW
	os.Stderr = errW
	code := runSecretKey(args)
	os.Stdout = origStdout
	os.Stderr = origStderr

	if err := outW.Close(); err != nil {
		t.Fatal(err)
	}
	if err := errW.Close(); err != nil {
		t.Fatal(err)
	}
	stdout, err := io.ReadAll(outR)
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := io.ReadAll(errR)
	if err != nil {
		t.Fatal(err)
	}
	if err := outR.Close(); err != nil {
		t.Fatal(err)
	}
	if err := errR.Close(); err != nil {
		t.Fatal(err)
	}
	return code, string(stdout), string(stderr)
}

func TestRunSecretKeyRollsBackProjectVariablesOnReleaseFailure(t *testing.T) {
	t.Run("corrupt_release_ciphertext", func(t *testing.T) {
		f := newServerStateKeyFixture(t)
		encProj, err := f.rotation.oldBox.Encrypt("project-secret")
		if err != nil {
			t.Fatal(err)
		}
		projVar, err := f.repo.Queries.CreateVariable(
			t.Context(),
			db.CreateVariableParams{
				ProjectID: 1,
				Name:      "PROJ_TOKEN",
				Value:     sql.NullString{String: encProj, Valid: true},
				Secret:    1,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		relVar, err := f.repo.Queries.CreateReleaseVariable(
			t.Context(),
			db.CreateReleaseVariableParams{
				ReleaseID: 1,
				Name:      "REL_TOKEN",
				Value:     sql.NullString{String: "corrupt-data", Valid: true},
				Secret:    1,
			},
		)
		if err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runSecretKeyCLI(t, f, []string{"rotate"})
		wantErr := fmt.Sprintf("error: decrypt release variable %d:", relVar.ID)
		if code != 1 || !strings.Contains(stderr, wantErr) {
			t.Fatalf(
				"code=%d stderr=%q, want code 1 and %q",
				code, stderr, wantErr,
			)
		}
		if stdout != "" {
			t.Fatalf("expected no stdout on failure, got %q", stdout)
		}

		afterProj, err := f.repo.Queries.GetVariable(t.Context(), projVar.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterProj.Value != projVar.Value {
			t.Fatal("project variable was not rolled back")
		}
		afterRel, err := f.repo.Queries.GetReleaseVariable(
			t.Context(),
			relVar.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		if afterRel.Value != relVar.Value {
			t.Fatal("release variable changed after failed rotation")
		}
	})

	t.Run("release_update_failure", func(t *testing.T) {
		f := newServerStateKeyFixture(t)
		encProj, err := f.rotation.oldBox.Encrypt("project-secret")
		if err != nil {
			t.Fatal(err)
		}
		encRel, err := f.rotation.oldBox.Encrypt("release-secret")
		if err != nil {
			t.Fatal(err)
		}
		projVar, err := f.repo.Queries.CreateVariable(
			t.Context(),
			db.CreateVariableParams{
				ProjectID: 1,
				Name:      "PROJ_TOKEN",
				Value:     sql.NullString{String: encProj, Valid: true},
				Secret:    1,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		relVar, err := f.repo.Queries.CreateReleaseVariable(
			t.Context(),
			db.CreateReleaseVariableParams{
				ReleaseID: 1,
				Name:      "REL_TOKEN",
				Value:     sql.NullString{String: encRel, Valid: true},
				Secret:    1,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		const trigger = `CREATE TRIGGER fail_release_var_update
BEFORE UPDATE ON release_variables
BEGIN
  SELECT RAISE(ABORT, 'simulated release update failure');
END`
		if _, err := f.repo.DB.ExecContext(t.Context(), trigger); err != nil {
			t.Fatal(err)
		}

		code, stdout, stderr := runSecretKeyCLI(t, f, []string{"rotate"})
		wantErr := fmt.Sprintf("error: update release variable %d:", relVar.ID)
		if code != 1 || !strings.Contains(stderr, wantErr) {
			t.Fatalf(
				"code=%d stderr=%q, want code 1 and %q",
				code, stderr, wantErr,
			)
		}
		if stdout != "" {
			t.Fatalf("expected no stdout on failure, got %q", stdout)
		}

		afterProj, err := f.repo.Queries.GetVariable(t.Context(), projVar.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterProj.Value != projVar.Value {
			t.Fatal("project variable was not rolled back after update failure")
		}
		afterRel, err := f.repo.Queries.GetReleaseVariable(
			t.Context(),
			relVar.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		if afterRel.Value != relVar.Value {
			t.Fatal("release variable changed after update failure")
		}
	})
}

func TestRunSecretKeyCountsAndPreservesNullAndEmptyVariables(t *testing.T) {
	for _, tc := range []struct {
		name      string
		plaintext bool
		args      []string
	}{
		{name: "normal", plaintext: false, args: []string{"rotate"}},
		{
			name:      "plaintext",
			plaintext: true,
			args:      []string{"rotate", "--plaintext"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newServerStateKeyFixture(t)
			projVal := "proj-value"
			relVal := "rel-value"
			if !tc.plaintext {
				var err error
				projVal, err = f.rotation.oldBox.Encrypt(projVal)
				if err != nil {
					t.Fatal(err)
				}
				relVal, err = f.rotation.oldBox.Encrypt(relVal)
				if err != nil {
					t.Fatal(err)
				}
			}

			projPop, err := f.repo.Queries.CreateVariable(
				t.Context(),
				db.CreateVariableParams{
					ProjectID: 1,
					Name:      "POPULATED",
					Value:     sql.NullString{String: projVal, Valid: true},
					Secret:    1,
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			projNull, err := f.repo.Queries.CreateVariable(
				t.Context(),
				db.CreateVariableParams{
					ProjectID: 1,
					Name:      "NULL_VAL",
					Value:     sql.NullString{},
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			projEmpty, err := f.repo.Queries.CreateVariable(
				t.Context(),
				db.CreateVariableParams{
					ProjectID: 1,
					Name:      "EMPTY_VAL",
					Value:     sql.NullString{String: "", Valid: true},
				},
			)
			if err != nil {
				t.Fatal(err)
			}

			relPop, err := f.repo.Queries.CreateReleaseVariable(
				t.Context(),
				db.CreateReleaseVariableParams{
					ReleaseID: 1,
					Name:      "POPULATED",
					Value:     sql.NullString{String: relVal, Valid: true},
					Secret:    1,
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			relNull, err := f.repo.Queries.CreateReleaseVariable(
				t.Context(),
				db.CreateReleaseVariableParams{
					ReleaseID: 1,
					Name:      "NULL_VAL",
					Value:     sql.NullString{},
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			relEmpty, err := f.repo.Queries.CreateReleaseVariable(
				t.Context(),
				db.CreateReleaseVariableParams{
					ReleaseID: 1,
					Name:      "EMPTY_VAL",
					Value:     sql.NullString{String: "", Valid: true},
				},
			)
			if err != nil {
				t.Fatal(err)
			}

			code, stdout, stderr := runSecretKeyCLI(t, f, tc.args)
			if code != 0 || stderr != "" {
				t.Fatalf("code=%d stderr=%q, want 0 and empty", code, stderr)
			}
			const wantCount = "Rotated 3 variable(s) and 3 release variable(s)" +
				" to a new key.\n"
			if !strings.Contains(stdout, wantCount) {
				t.Fatalf("stdout missing count %q: %q", wantCount, stdout)
			}

			rawKey, err := base64.StdEncoding.DecodeString(
				extractNewKey(t, stdout),
			)
			if err != nil {
				t.Fatal(err)
			}
			newBox, err := secret.NewBox(rawKey)
			if err != nil {
				t.Fatal(err)
			}

			gotProjPop, err := f.repo.Queries.GetVariable(
				t.Context(),
				projPop.ID,
			)
			if err != nil {
				t.Fatal(err)
			}
			plain, err := newBox.Decrypt(gotProjPop.Value.String)
			if err != nil || plain != "proj-value" {
				t.Fatalf("decrypt rotated variable failed: %v", err)
			}
			if _, err := f.rotation.oldBox.Decrypt(
				gotProjPop.Value.String,
			); err == nil {
				t.Fatal("old key still decrypts rotated variable")
			}

			gotProjNull, err := f.repo.Queries.GetVariable(
				t.Context(),
				projNull.ID,
			)
			if err != nil {
				t.Fatal(err)
			}
			if gotProjNull.Value.Valid {
				t.Fatalf("null variable changed: %+v", gotProjNull.Value)
			}

			gotProjEmpty, err := f.repo.Queries.GetVariable(
				t.Context(),
				projEmpty.ID,
			)
			if err != nil {
				t.Fatal(err)
			}
			if !gotProjEmpty.Value.Valid || gotProjEmpty.Value.String != "" {
				t.Fatalf("empty variable changed: %+v", gotProjEmpty.Value)
			}

			gotRelPop, err := f.repo.Queries.GetReleaseVariable(
				t.Context(),
				relPop.ID,
			)
			if err != nil {
				t.Fatal(err)
			}
			plain, err = newBox.Decrypt(gotRelPop.Value.String)
			if err != nil || plain != "rel-value" {
				t.Fatalf("decrypt rotated release variable failed: %v", err)
			}
			if _, err := f.rotation.oldBox.Decrypt(
				gotRelPop.Value.String,
			); err == nil {
				t.Fatal("old key still decrypts rotated release variable")
			}

			gotRelNull, err := f.repo.Queries.GetReleaseVariable(
				t.Context(),
				relNull.ID,
			)
			if err != nil {
				t.Fatal(err)
			}
			if gotRelNull.Value.Valid {
				t.Fatalf("null release variable changed: %+v", gotRelNull.Value)
			}

			gotRelEmpty, err := f.repo.Queries.GetReleaseVariable(
				t.Context(),
				relEmpty.ID,
			)
			if err != nil {
				t.Fatal(err)
			}
			if !gotRelEmpty.Value.Valid || gotRelEmpty.Value.String != "" {
				t.Fatalf(
					"empty release variable changed: %+v",
					gotRelEmpty.Value,
				)
			}
		})
	}
}
