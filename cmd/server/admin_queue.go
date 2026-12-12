package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
)

func writeCLIError(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format+"\n", args...)
}

func runAdminQueue(args []string) int {
	return runAdminQueueIO(args, os.Stdout, os.Stderr)
}

func runAdminQueueIO(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		writeCLIError(
			stderr,
			"Usage: durpdeploy admin queue <list|resolve> [flags]",
		)
		return 1
	}
	switch args[0] {
	case "list":
		return runAdminQueueList(args[1:], stdout, stderr)
	case "resolve":
		return runAdminQueueResolve(args[1:], stdout, stderr)
	default:
		writeCLIError(
			stderr,
			"unknown admin queue subcommand %q; use \"list\" or \"resolve\"",
			args[0],
		)
		return 1
	}
}

func runAdminQueueList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("queue list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if fs.NArg() != 0 {
		writeCLIError(stderr, "Usage: durpdeploy admin queue list")
		return 1
	}
	settings, ok := loadCommandConfig()
	if !ok {
		return 1
	}
	dbConn, err := migrate.Run(loadDSNWithLookup(settings.LookupEnv))
	if err != nil {
		writeCLIError(stderr, "error: open database: %v", err)
		return 1
	}
	defer closeOnExit(dbConn)
	repo := repository.New(dbConn)
	ctx := context.Background()
	slots, err := repo.DeploymentQueueDiagnostics(ctx)
	if err != nil {
		writeCLIError(stderr, "error: diagnose deployment queues: %v", err)
		return 1
	}
	orphaned, err := repo.OrphanedRemoteDeployments(ctx)
	if err != nil {
		writeCLIError(
			stderr,
			"error: diagnose orphaned remote deployments: %v",
			err,
		)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{
		"status":               "ok",
		"slots":                slots,
		"orphaned_deployments": orphaned,
	}); err != nil {
		writeCLIError(stderr, "error: encode diagnostics: %v", err)
		return 1
	}
	return 0
}

func runAdminQueueResolve(args []string, stdout, stderr io.Writer) int {
	id, actorEmail, reason, ack, ok := parseAdminQueueResolveArgs(args, stderr)
	if !ok {
		return 1
	}
	if !ack {
		writeCLIError(
			stderr,
			"error: --acknowledge-unconfirmed-cleanup is required",
		)
		return 1
	}
	normalizedReason, err := repository.NormalizeQueueResolveReason(reason)
	if err != nil {
		writeCLIError(stderr, "error: %v", err)
		return 1
	}
	if actorEmail == "" {
		writeCLIError(stderr, "error: --actor <admin-email> is required")
		return 1
	}
	settings, ok := loadCommandConfig()
	if !ok {
		return 1
	}
	dbConn, err := migrate.Run(loadDSNWithLookup(settings.LookupEnv))
	if err != nil {
		writeCLIError(stderr, "error: open database: %v", err)
		return 1
	}
	defer closeOnExit(dbConn)
	repo := repository.New(dbConn)
	ctx := context.Background()
	user, err := repo.Queries.GetUserByEmail(ctx, actorEmail)
	if errors.Is(err, sql.ErrNoRows) {
		writeCLIError(stderr, "error: admin user not found: %s", actorEmail)
		return 1
	}
	if err != nil {
		writeCLIError(stderr, "error: lookup actor: %v", err)
		return 1
	}
	if user.Role != "admin" {
		writeCLIError(
			stderr,
			"error: user %s does not have global admin role",
			actorEmail,
		)
		return 1
	}
	details, err := json.Marshal(map[string]any{
		"source":      "cli",
		"actor_email": user.Email,
	})
	if err != nil {
		writeCLIError(stderr, "error: encode audit details: %v", err)
		return 1
	}
	result, err := repo.ResolveOrphanedDeploymentQueue(
		ctx,
		id,
		normalizedReason,
		db.CreateAuditLogParams{
			UserID:  sql.NullInt64{Int64: user.ID, Valid: true},
			Details: sql.NullString{String: string(details), Valid: true},
		},
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeCLIError(stderr, "error: deployment %d not found", id)
		} else {
			writeCLIError(stderr, "error: %v", err)
		}
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(result); err != nil {
		writeCLIError(stderr, "error: encode result: %v", err)
		return 1
	}
	return 0
}

func parseAdminQueueResolveArgs(
	args []string,
	stderr io.Writer,
) (int64, string, string, bool, bool) {
	// Support `resolve <id> --flags` in addition to `resolve --flags <id>`.
	var positionalID string
	flagArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		positionalID = args[0]
		flagArgs = args[1:]
	}
	fs := flag.NewFlagSet("queue resolve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	idFlag := fs.Int64("deployment-id", 0, "deployment ID to resolve")
	actorFlag := fs.String("actor", "", "global administrator email for audit")
	reasonFlag := fs.String("reason", "", "audit reason for override")
	ackFlag := fs.Bool(
		"acknowledge-unconfirmed-cleanup",
		false,
		"acknowledge unconfirmed remote cleanup on revoked or missing agents",
	)
	if err := fs.Parse(flagArgs); err != nil {
		return 0, "", "", false, false
	}
	id := *idFlag
	if positionalID != "" && id != 0 {
		writeCLIError(
			stderr,
			"error: specify deployment ID either positionally or with --deployment-id",
		)
		return 0, "", "", false, false
	}
	if fs.NArg() > 0 {
		if positionalID != "" || id != 0 || fs.NArg() > 1 {
			writeCLIError(
				stderr,
				"Usage: durpdeploy admin queue resolve <deployment-id> --actor <admin-email> --acknowledge-unconfirmed-cleanup --reason <text>",
			)
			return 0, "", "", false, false
		}
		positionalID = fs.Arg(0)
	}
	if id == 0 && positionalID != "" {
		parsed, err := strconv.ParseInt(positionalID, 10, 64)
		if err != nil || parsed <= 0 {
			writeCLIError(
				stderr,
				"error: invalid deployment ID %q",
				positionalID,
			)
			return 0, "", "", false, false
		}
		id = parsed
	}
	if id <= 0 {
		writeCLIError(stderr, "error: a positive deployment ID is required")
		return 0, "", "", false, false
	}
	return id, strings.TrimSpace(*actorFlag), *reasonFlag, *ackFlag, true
}
