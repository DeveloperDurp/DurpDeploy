package testutil

import (
	"os"

	"github.com/testcontainers/testcontainers-go"
)

// Only disposable Docker CI databases can lose their data on container stop.
func useDatabaseTmpfs() bool {
	return os.Getenv("GITLAB_CI") == "true" &&
		os.Getenv("DURPDEPLOY_CONTAINER_RUNTIME") == "docker" &&
		os.Getenv("DURPDEPLOY_RESILIENCE_PROFILE") != "controlled"
}

// PostgresStorage selects storage for a disposable PostgreSQL fixture.
func PostgresStorage() testcontainers.ContainerCustomizer {
	var mounts map[string]string
	if useDatabaseTmpfs() {
		mounts = map[string]string{
			"/var/lib/postgresql/data": "size=512m,nosuid,nodev",
		}
	}
	return testcontainers.WithTmpfs(mounts)
}

// SQLServerTmpfs selects storage for a disposable SQL Server fixture.
func SQLServerTmpfs() map[string]string {
	if !useDatabaseTmpfs() {
		return nil
	}
	return map[string]string{
		"/var/opt/mssql/data": "size=512m,uid=10001,mode=0700,nosuid,nodev",
	}
}
