package handler_test

import (
	"os"
	"testing"

	"durpdeploy/internal/testenv"
	"durpdeploy/internal/testutil/dbfixture"
)

var handlerPostgres, handlerSQLServer dbfixture.Server

func TestMain(m *testing.M) {
	if err := os.Setenv(
		"DURPDEPLOY_EXECUTION_BOUNDARY",
		"development",
	); err != nil {
		panic(err)
	}
	os.Exit(dbfixture.Run(&handlerPostgres, &handlerSQLServer,
		func() int { return testenv.Run(m) }))
}
