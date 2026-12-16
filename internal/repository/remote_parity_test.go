package repository_test

import (
	"testing"

	"durpdeploy/internal/repository"

	"github.com/testcontainers/testcontainers-go"
)

func TestDispatchDatabaseParity(t *testing.T) {
	testcontainers.SkipIfProviderIsNotHealthy(t)
	for _, engine := range []string{"postgres", "mssql"} {
		t.Run(engine, func(t *testing.T) {
			t.Parallel()
			backend := "PostgreSQL"
			if engine == "mssql" {
				backend = "SQLServer"
			}
			r := repository.New(repository.OpenRepositoryDatabase(t, backend))
			seedRemoteFixture(t, r)
			runAgentFleetDatabaseParity(t, r)
			runRemoteAtomicity(t, r)
			runRemoteStepStartEligibility(t, r)
			runProjectMembershipIntegerContract(t, r)
			runStagingStorageParity(t, r)
			// Use a fresh migrated database for receipt state and suppression.
			receipts := repository.New(
				repository.OpenRepositoryDatabase(t, backend),
			)
			seedRemoteFixture(t, receipts)
			runRemoteLogReceiptParity(t, receipts)
		})
	}
}
