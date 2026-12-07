package handler_test

import (
	"fmt"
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
	status := testenv.Run(m)
	for _, server := range []*dbfixture.Server{&handlerPostgres, &handlerSQLServer} {
		if err := server.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "remove handler fixture server:", err)
			status = 1
		}
	}
	os.Exit(status)
}
