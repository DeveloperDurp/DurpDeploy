//go:build ignore

// Build the blank database once for the pipeline's race-enabled tests.
package main

import (
	"log"
	"os"

	"durpdeploy/internal/testutil/sqlitefixture"
)

func main() {
	const path = "artifacts/browser-bin/api.test.db"
	data, err := sqlitefixture.NewTemplate()
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		log.Fatal(err)
	}
}
