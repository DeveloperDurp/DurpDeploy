package agentserver_test

import (
	"fmt"
	"os"
	"testing"

	"durpdeploy/internal/testenv"
	"durpdeploy/internal/testutil/dbfixture"
)

var pollSQLServer dbfixture.Server

func TestMain(m *testing.M) {
	status := testenv.Run(m)
	if err := pollSQLServer.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "remove poll fixture server:", err)
		status = 1
	}
	os.Exit(status)
}
