package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/testutil"

	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func serverStateParityDSN(t *testing.T, engine string) string {
	t.Helper()
	if engine == "mssql" {
		return testutil.SQLServerDSN(t)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	container, err := postgres.Run(
		ctx,
		"harbor.durp.info/dockerhub/library/postgres:16-alpine",
		postgres.WithDatabase("rotation"),
		postgres.WithUsername("rotation"),
		postgres.WithPassword("fixture-only"),
		testutil.PostgresStorage(),
		postgres.BasicWaitStrategies(),
	)
	testutil.CleanupContainer(t, container)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	return dsn
}

func seedParityState(t *testing.T, f serverStateKeyFixture, engine string) {
	t.Helper()
	for _, store := range serverStateStores {
		for _, statement := range store.setup {
			if _, err := f.repo.DB.ExecContext(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
		value, err := f.rotation.oldBox.Encrypt(store.name)
		if err != nil {
			t.Fatal(err)
		}
		statement := store.insert
		zero := "0x" + strings.Repeat("00", 32)
		if engine == "postgres" {
			zero = "decode('" + strings.Repeat("00", 32) + "','hex')"
		}
		statement = strings.ReplaceAll(statement, "zeroblob(32)", zero)
		statement = strings.ReplaceAll(
			statement,
			"printf('%064d',1)",
			"'"+strings.Repeat("0", 63)+"1'",
		)
		if store.enrollment {
			encoded, err := json.Marshal(
				map[string]string{"encrypted_seed": value, "extra": "retained"},
			)
			if err != nil {
				t.Fatal(err)
			}
			value = string(encoded)
		}
		var errInsert error
		if store.name == "totp" {
			_, errInsert = f.repo.DB.ExecContext(
				t.Context(),
				statement,
				[]byte(value),
			)
		} else {
			_, errInsert = f.repo.DB.ExecContext(t.Context(), statement, value)
		}
		if errInsert != nil {
			t.Fatalf("seed %s: %v", store.name, errInsert)
		}
	}
}

type parityVariables struct {
	vars    []db.Variable
	relVars []db.ReleaseVariable
}

func seedParityVariables(
	t *testing.T,
	f serverStateKeyFixture,
) parityVariables {
	t.Helper()
	encVar, err := f.rotation.oldBox.Encrypt("parity-project-variable")
	if err != nil {
		t.Fatal(err)
	}
	encRelVar, err := f.rotation.oldBox.Encrypt("parity-release-variable")
	if err != nil {
		t.Fatal(err)
	}
	for _, params := range []db.CreateVariableParams{
		{
			ProjectID:     1,
			Name:          "PARITY_SECRET",
			Value:         sql.NullString{String: encVar, Valid: true},
			EnvironmentID: sql.NullInt64{Int64: 1, Valid: true},
			Secret:        1,
			IsCredential:  1,
			ExpiresAt:     123456,
			RotationDueAt: 123000,
		},
		{
			ProjectID: 1,
			Name:      "PARITY_NULL",
			Value:     sql.NullString{},
		},
		{
			ProjectID: 1,
			Name:      "PARITY_EMPTY",
			Value:     sql.NullString{String: "", Valid: true},
		},
	} {
		if _, err := f.repo.Queries.CreateVariable(
			t.Context(),
			params,
		); err != nil {
			t.Fatalf("seed variable %s: %v", params.Name, err)
		}
	}
	for _, params := range []db.CreateReleaseVariableParams{
		{
			ReleaseID:     1,
			Name:          "PARITY_SECRET",
			Value:         sql.NullString{String: encRelVar, Valid: true},
			EnvironmentID: sql.NullInt64{Int64: 1, Valid: true},
			Secret:        1,
		},
		{
			ReleaseID: 1,
			Name:      "PARITY_NULL",
			Value:     sql.NullString{},
		},
		{
			ReleaseID: 1,
			Name:      "PARITY_EMPTY",
			Value:     sql.NullString{String: "", Valid: true},
		},
	} {
		if _, err := f.repo.Queries.CreateReleaseVariable(
			t.Context(),
			params,
		); err != nil {
			t.Fatalf("seed release variable %s: %v", params.Name, err)
		}
	}
	return readParityVariables(t, f)
}

func readParityVariables(
	t *testing.T,
	f serverStateKeyFixture,
) parityVariables {
	t.Helper()
	vars, err := f.repo.Queries.ListAllVariables(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	relVars, err := f.repo.Queries.ListAllReleaseVariables(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return parityVariables{vars: vars, relVars: relVars}
}

func rotateParityTransaction(
	t *testing.T,
	f serverStateKeyFixture,
	plaintext bool,
) (int, int, error) {
	t.Helper()
	rotation := f.rotation
	rotation.plaintext = plaintext
	var varCount, relVarCount int
	err := f.repo.WithTx(t.Context(), func(q *db.Queries) error {
		var err error
		varCount, err = rotateProjectVariables(t.Context(), q, rotation)
		if err != nil {
			return err
		}
		relVarCount, err = rotateReleaseVariables(t.Context(), q, rotation)
		if err != nil {
			return err
		}
		return rotateStoredCredentials(t.Context(), q, rotation)
	})
	return varCount, relVarCount, err
}

func TestServerStateKeyRotationBackendParity(t *testing.T) {
	for _, engine := range []string{"postgres", "mssql"} {
		t.Run(engine, func(t *testing.T) {
			f := newServerStateKeyFixtureDSN(t, serverStateParityDSN(t, engine))
			seedParityState(t, f, engine)
			beforeVars := seedParityVariables(t, f)
			before := make([][]any, len(serverStateStores))
			ciphertext := make([]string, len(serverStateStores))
			for i, store := range serverStateStores {
				before[i] = rotationMetadata(t, f.repo.DB, store.metadata)
				ciphertext[i] = store.ciphertext(t, f)
			}
			assertCorruptBackendRotationRollsBack(t, f, ciphertext, beforeVars)
			if _, _, err := rotateParityTransaction(t, f, true); err == nil {
				t.Fatal("backend plaintext rotation accepted encrypted state")
			}
			if got := readParityVariables(t, f); !reflect.DeepEqual(
				got,
				beforeVars,
			) {
				t.Fatal("variables changed after plaintext rejection rollback")
			}
			varCount, relVarCount, err := rotateParityTransaction(t, f, false)
			if err != nil {
				t.Fatal(err)
			}
			if varCount != len(beforeVars.vars) ||
				relVarCount != len(beforeVars.relVars) {
				t.Fatalf(
					"rotated counts = (%d, %d), want (%d, %d)",
					varCount, relVarCount,
					len(beforeVars.vars), len(beforeVars.relVars),
				)
			}
			assertBackendStateRotation(t, f, before)
			assertBackendVariableRotation(t, f, beforeVars)
		})
	}
}

func assertCorruptBackendRotationRollsBack(
	t *testing.T,
	f serverStateKeyFixture,
	ciphertext []string,
	beforeVars parityVariables,
) {
	t.Helper()
	// The last store must roll back all earlier ciphertext updates.
	if _, err := f.repo.DB.ExecContext(
		t.Context(),
		"UPDATE argocd_package_bundles SET chart_ciphertext = ?",
		"invalid",
	); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rotateParityTransaction(t, f, false); err == nil {
		t.Fatal("corrupt backend rotation succeeded")
	}
	if got := readParityVariables(t, f); !reflect.DeepEqual(
		got,
		beforeVars,
	) {
		t.Fatal("variables changed after stored-state rollback")
	}
	for i, store := range serverStateStores[:len(serverStateStores)-1] {
		if store.ciphertext(t, f) != ciphertext[i] {
			t.Fatalf("%s changed after rollback", store.name)
		}
	}
	if _, err := f.repo.DB.ExecContext(
		t.Context(),
		"UPDATE argocd_package_bundles SET chart_ciphertext = ?",
		ciphertext[len(ciphertext)-1],
	); err != nil {
		t.Fatal(err)
	}
}

func assertBackendVariableRotation(
	t *testing.T,
	f serverStateKeyFixture,
	before parityVariables,
) {
	t.Helper()
	after := readParityVariables(t, f)
	if len(after.vars) != len(before.vars) {
		t.Fatalf("variable count changed: %d != %d",
			len(after.vars), len(before.vars))
	}
	for i, prev := range before.vars {
		curr := after.vars[i]
		assertRotatedLegacyValue(
			t,
			f,
			"variable "+prev.Name,
			prev.Value,
			curr.Value,
			"parity-project-variable",
		)
		prev.Value = sql.NullString{}
		curr.Value = sql.NullString{}
		if !reflect.DeepEqual(prev, curr) {
			t.Fatalf("variable %s metadata changed", prev.Name)
		}
	}
	if len(after.relVars) != len(before.relVars) {
		t.Fatalf("release variable count changed: %d != %d",
			len(after.relVars), len(before.relVars))
	}
	for i, prev := range before.relVars {
		curr := after.relVars[i]
		assertRotatedLegacyValue(
			t,
			f,
			"release variable "+prev.Name,
			prev.Value,
			curr.Value,
			"parity-release-variable",
		)
		prev.Value = sql.NullString{}
		curr.Value = sql.NullString{}
		if !reflect.DeepEqual(prev, curr) {
			t.Fatalf("release variable %s metadata changed", prev.Name)
		}
	}
}

func assertRotatedLegacyValue(
	t *testing.T,
	f serverStateKeyFixture,
	label string,
	before sql.NullString,
	after sql.NullString,
	wantPlain string,
) {
	t.Helper()
	if !before.Valid || before.String == "" {
		if after != before {
			t.Fatalf("%s empty/null representation changed", label)
		}
		return
	}
	if !after.Valid {
		t.Fatalf("%s became null after rotation", label)
	}
	plain, err := f.rotation.newBox.Decrypt(after.String)
	if err != nil || plain != wantPlain {
		t.Fatalf("%s new-key recovery failed: %v", label, err)
	}
	if _, err := f.rotation.oldBox.Decrypt(after.String); err == nil {
		t.Fatalf("%s old key still decrypts", label)
	}
}

func assertBackendStateRotation(
	t *testing.T,
	f serverStateKeyFixture,
	before [][]any,
) {
	t.Helper()
	for i, store := range serverStateStores {
		value := store.ciphertext(t, f)
		plain, err := f.rotation.newBox.Decrypt(value)
		if err != nil || plain != store.name {
			t.Fatalf("%s new-key recovery failed: %v", store.name, err)
		}
		if _, err := f.rotation.oldBox.Decrypt(value); err == nil {
			t.Fatalf("%s old key still decrypts", store.name)
		}
		if after := rotationMetadata(
			t,
			f.repo.DB,
			store.metadata,
		); !reflect.DeepEqual(
			before[i],
			after,
		) {
			t.Fatalf("%s metadata changed", store.name)
		}
	}
}
