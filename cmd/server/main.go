package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	// Embed the IANA time zone database so TZ-dependent rendering works in
	// scratch/distroless container images without a tzdata package.
	_ "time/tzdata"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	"durpdeploy/internal/agentserver"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/buildinfo"
	startupconfig "durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/dispatch"
	"durpdeploy/internal/events"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/handler/api"
	"durpdeploy/internal/maintenance"
	"durpdeploy/internal/metrics"
	"durpdeploy/internal/mfa"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/notify"
	"durpdeploy/internal/oidc"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/rollout"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/scheduler"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"
)

// defaultDSN mirrors the historical hardcoded DSN. Production overrides it
// via DURPDEPLOY_DB (see loadDSNWithLookup).
const defaultDSN = startupconfig.DefaultDSN

type oidcServicesConfig struct {
	Config       oidc.Config
	Repository   *repository.Repository
	Box          *secret.Box
	HTTPClient   *http.Client
	CookieSecure bool
	Now          func() time.Time
}

type oidcServices struct {
	enabled      bool
	provider     *oidc.Provider
	transactions *oidc.TransactionStore
}

func newOIDCServices(config oidcServicesConfig) (oidcServices, error) {
	if !config.Config.Enabled {
		return oidcServices{}, nil
	}

	codec, err := oidc.NewTransactionCookieCodec(
		config.Box,
		oidc.TransactionCookieConfig{
			Secure: config.CookieSecure,
			Now:    config.Now,
		},
	)
	if err != nil {
		return oidcServices{}, fmt.Errorf(
			"new OIDC transaction cookie: %w",
			err,
		)
	}
	transactions, err := oidc.NewTransactionStore(oidc.TransactionStoreOptions{
		Repository: config.Repository, CookieCodec: codec,
	})
	if err != nil {
		return oidcServices{}, fmt.Errorf("new OIDC transaction store: %w", err)
	}
	provider, err := oidc.NewProvider(oidc.ProviderOptions{
		Config:     config.Config,
		HTTPClient: config.HTTPClient,
		Now:        config.Now,
	})
	if err != nil {
		return oidcServices{}, fmt.Errorf("new OIDC provider: %w", err)
	}
	return oidcServices{
		enabled:      true,
		provider:     provider,
		transactions: transactions,
	}, nil
}

func main() {
	// ponytail: subcommand dispatcher in main() instead of a CLI framework
	// (cobra/urfave). Three subcommands do not justify a dependency; if the
	// surface grows past ~6 subcommands, pull in cobra + huh.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "admin":
			os.Exit(runAdmin(os.Args[2:]))
		case "audit":
			os.Exit(runAudit(os.Args[2:]))
		case "secret-key":
			os.Exit(runSecretKey(os.Args[2:]))
		case "tokens":
			os.Exit(runTokens(os.Args[2:]))
		case "dev-agent-identity":
			os.Exit(runDevAgentIdentity())
		case "version", "--version", "-v":
			fmt.Println("durpdeploy " + buildinfo.Current().String())
			os.Exit(0)
		case "help", "--help", "-h":
			fmt.Println(
				"Usage: durpdeploy [admin create --email X --password Y | admin queue list/resolve] [audit prune [--days N]] [secret-key rotate [--plaintext]] [tokens create/list/revoke] [version] [help]",
			)
			fmt.Println("With no subcommand, starts the HTTP server.")
			os.Exit(0)
		}
	}
	runServer()
}

// loadDSNWithLookup returns the SQLite DSN from DURPDEPLOY_DB, falling back to
// the local-dev default.
func loadDSNWithLookup(lookup startupconfig.Lookup) string {
	if dsn, _ := lookup("DURPDEPLOY_DB"); dsn != "" {
		return dsn
	}
	return defaultDSN
}

// loadAddrWithLookup returns the HTTP listen address from DURPDEPLOY_ADDR,
// falling back to the default :8080 address.
func loadAddrWithLookup(lookup startupconfig.Lookup) string {
	if addr, _ := lookup("DURPDEPLOY_ADDR"); addr != "" {
		return addr
	}
	return startupconfig.Defaults().Addr
}

func loadCommandConfig() (startupconfig.Config, bool) {
	settings, err := startupconfig.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "configuration:", err)
		return startupconfig.Config{}, false
	}
	if err := validateConfiguredDSN(settings.LookupEnv); err != nil {
		fmt.Fprintln(os.Stderr, "configuration:", err)
		return startupconfig.Config{}, false
	}
	return settings, true
}

// runServer starts the HTTP server. This is the body of the former main().
func runServer() {
	// Registered before anything else (migrations, recovery) so a signal
	// arriving during startup is queued on the channel instead of being
	// handled by Go's default disposition (immediate process termination),
	// which would skip the KillAll cleanup below.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(stop)
	startup, err := loadServerStartup()
	if err != nil {
		log.Fatalf("startup configuration: %v", err)
	}
	agentConfig, err := loadAgentListenerConfigWithLookup(
		startup.settings.LookupEnv,
	)
	if err != nil {
		log.Fatalf("agent listener configuration: %v", err)
	}

	slog.SetDefault(
		slog.New(
			slog.NewJSONHandler(
				os.Stdout,
				&slog.HandlerOptions{Level: slog.LevelInfo},
			),
		),
	)
	slog.Info("DurpDeploy build", "build", buildinfo.Current())

	mfaConfig, oidcConfig := startup.mfa, startup.oidc
	slog.Info(
		"MFA configuration loaded",
		"webauthn_enabled", mfaConfig.WebAuthn.Enabled,
		"cookie_secure", mfaConfig.CookieSecure,
	)

	box := startup.box
	mfaService := mfa.NewService(mfaConfig, box)

	dbConn, err := migrate.Run(loadDSNWithLookup(startup.settings.LookupEnv))
	if err != nil {
		log.Fatalf("migration failed: %v", err)
	}
	defer closeOnExit(dbConn)
	slog.Info("database ready")

	repo := repository.NewConfigured(dbConn, startup.settings)
	repo.SetSecretBox(box)
	if err := repo.MigrateArgoInstances(context.Background()); err != nil {
		log.Fatalf("ArgoCD instance migration: %v", err)
	}
	if err := prepareArtifactWorkspace(repo); err != nil {
		log.Fatalf("artifact workspace: %v", err)
	}
	broker := runner.NewLogBroker()
	prom := metrics.New(repo, broker)
	rnr := runner.New(repo, broker)
	rnr.SetMetrics(prom)

	// Event bus for Slack/email/Gotify notifications on deployment
	// start/success/failure (Stage 3). Every event is recorded to
	// notification_events regardless of whether any notifier is actually
	// configured, so /admin/notifications is useful even with nothing set up.
	bus := events.NewBus(repo)
	bus.SetMetrics(prom)
	bus.Register(notify.NewSlackNotifier())
	bus.Register(
		notify.NewEmailNotifier(
			notify.LoadSMTPConfig(startup.settings.LookupEnv),
		),
	)
	bus.Register(notify.NewGotifyNotifier())
	bus.Register(notify.NewDiscordNotifier())
	rnr.SetEventBus(bus)
	parser := cron.NewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
	)
	sched := scheduler.New(repo, rnr)
	sched.SetMetrics(prom)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	authHandler := handler.NewAuthHandler(repo)
	authHandler.SetMFAService(mfaService)
	authHandler.SetOIDCDisplayName(oidcConfig.DisplayName)
	oidcServices, err := newOIDCServices(oidcServicesConfig{
		Config:       oidcConfig,
		Repository:   repo,
		Box:          box,
		HTTPClient:   &http.Client{Timeout: 10 * time.Second},
		CookieSecure: mfaConfig.CookieSecure,
		Now:          time.Now,
	})
	if err != nil {
		log.Fatalf("OIDC service: %v", err)
	}
	if oidcServices.enabled {
		authHandler.SetOIDCLogin(
			oidcServices.provider,
			oidcServices.transactions,
		)
		issuerURL, err := url.Parse(oidcConfig.Issuer)
		if err != nil {
			log.Fatalf("OIDC issuer: %v", err)
		}
		slog.Info(
			"OIDC enabled",
			"enabled", true,
			"display_name", oidcConfig.DisplayName,
			"issuer_host", issuerURL.Hostname(),
		)
	}
	browserListener, err := net.Listen(
		"tcp",
		loadAddrWithLookup(startup.settings.LookupEnv),
	)
	if err != nil {
		log.Fatalf("browser listener: %v", err)
	}
	defer closeOnExit(browserListener)
	pairingService, err := agentserver.NewPairingService(
		agentserver.PairingConfig{
			Repository: repo, Identity: agentConfig.identity,
			PullEndpoint: agentConfig.pullEndpoint,
			Secrets:      box, Now: time.Now,
		},
	)
	if err != nil {
		log.Fatalf("agent pairing service: %v", err)
	}
	dispatcher := dispatch.New(repo)
	agentRuntime, err := startAgentListener(ctx, agentConfig,
		agentListenerDependencies{
			repo: repo, dispatcher: dispatcher,
			broker: broker, eventBus: bus, metrics: prom,
		})
	if err != nil {
		closeOnExit(browserListener)
		cancel()
		log.Fatalf("agent listener: %v", err)
	}
	slog.Info(
		"agent listener started",
		"addr",
		agentRuntime.listener.Addr().String(),
	)
	metricsRuntime, err := startMetricsListener(
		ctx,
		startup.settings,
		repo,
		prom,
	)
	if err != nil {
		_ = agentRuntime.shutdown(context.Background())
		closeOnExit(browserListener)
		cancel()
		log.Fatalf("metrics listener: %v", err)
	}
	if metricsRuntime != nil {
		slog.Info(
			"metrics listener started",
			"addr",
			metricsRuntime.listener.Addr().String(),
		)
	}
	if err := maintenance.StartLitestreamCheckWithConfig(
		ctx,
		bus,
		startup.backup,
	); err != nil {
		log.Fatalf("backup health check: %v", err)
	}
	r := server.NewRouterWithAgentManagement(
		repo,
		rnr,
		parser,
		authHandler,
		pairingService,
		oidcServices.enabled,
		prom,
	)

	// Recover deployments that were created but never picked up by a
	// runner goroutine (process restarted, container OOM, manual kill,
	// etc.). Without this, a deployment sitting in "pending" stays there
	// forever — the HTTP handler launched the runner as a goroutine and
	// that goroutine dies with the process.
	if err := repo.MaintainArtifactGates(ctx); err != nil {
		slog.Error("artifact gate maintenance", "err", err)
	}
	var shutdownWG sync.WaitGroup
	shutdownWG.Go(func() {
		api.NewStepHandler(repo).RunGitStepChecks(ctx)
	})
	recoverPendingDeployments(ctx, rnr, repo)
	if err := rnr.RecoverAutoApproveArtifactGates(ctx); err != nil {
		slog.Error("artifact gate auto-approval recovery", "err", err)
	}
	go maintainServerState(ctx, repo, rnr)
	go rnr.ServeQueue(ctx)
	rolloutCoord := rollout.New(repo, rnr)
	rolloutCoord.Start(ctx)
	defer rolloutCoord.Stop()
	sched.Start(ctx)
	defer sched.Stop()

	addr := browserListener.Addr().String()
	srv := newConfiguredHTTPServer(addr, r, startup.settings.Limits.HTTP)

	// Graceful shutdown: on SIGINT/SIGTERM, stop accepting new connections
	// and SIGKILL any in-flight deploy step's process group so a restart
	// never leaves an orphaned bash tree running as the server's user
	// (P1-3). The runner keeps running in the background (its context is
	// context.Background(), not tied to srv's lifetime) — KillAll is what
	// actually stops the child processes. The WaitGroup ensures runServer
	// (and thus main) does not return until KillAll and the Git worker finish,
	// so the process does not exit mid-cleanup.
	shutdownWG.Add(1)
	go func() {
		defer shutdownWG.Done()
		<-stop
		slog.Info("shutdown signal received, draining")
		shutdownCtx, shutdownCancel := context.WithTimeout(
			context.Background(),
			10*time.Second,
		)
		defer shutdownCancel()
		rnr.BeginShutdown()
		cancel()
		if err := agentRuntime.shutdown(shutdownCtx); err != nil {
			slog.Error("agent shutdown failed", "err", err)
		}
		if err := metricsRuntime.shutdown(shutdownCtx); err != nil {
			slog.Error("metrics shutdown failed", "err", err)
		}
		_ = srv.Shutdown(shutdownCtx)
		rolloutCoord.Stop()
		rnr.KillAll()
	}()

	slog.Info("server starting", "addr", addr)
	if err := srv.Serve(browserListener); err != nil &&
		!errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server failed: %v", err)
	}
	shutdownWG.Wait()
}

// recoverPendingDeployments scans for deployments left in "pending"
// status and re-launches their runners. Called once at server startup
// (see runServer).
//
// Runner admission uses a conditional transition under the environment lock,
// so the queue worker and recovery can safely observe the same pending row.
func recoverPendingDeployments(
	ctx context.Context,
	rnr *runner.DeploymentRunner,
	repo *repository.Repository,
) {
	var (
		failed      []db.Deployment
		unconfirmed []db.Deployment
		recoveredAt int64
	)
	err := repo.WithQueueMaintenanceTx(
		ctx,
		func(ctx context.Context, q *db.Queries) error {
			now, err := q.CurrentUnixTime(ctx)
			if err != nil {
				return err
			}
			recoveredAt = now
			timestamp := sql.NullInt64{Int64: now, Valid: true}
			if _, err := q.CancelOrphanedRemoteStepRuns(ctx, now); err != nil {
				return err
			}
			unconfirmed, err = q.MarkUnreconciledLocalDeployments(
				ctx,
				timestamp,
			)
			if err != nil {
				return err
			}
			if err := repository.RecordStartupRecovery(ctx, q, unconfirmed,
				repository.RecoveryCleanupUnconfirmed); err != nil {
				return err
			}
			failed, err = q.FailOrphanedDeployments(ctx, timestamp)
			if err != nil {
				return err
			}
			if err := repository.RecordStartupRecovery(ctx, q, failed,
				repository.RecoveryOrphanFailed); err != nil {
				return err
			}
			if err := q.CancelTerminalArtifactGates(ctx); err != nil {
				return err
			}
			return q.ReconcileTerminalVerifications(ctx)
		},
	)
	if err != nil {
		slog.Error("startup recovery: fail orphaned deployments", "err", err)
	} else {
		repo.RecordDeploymentCompletions(
			repository.DeploymentCompletionsFromRows(unconfirmed, recoveredAt),
		)
		repo.RecordDeploymentCompletions(
			repository.DeploymentCompletionsFromRows(failed, recoveredAt),
		)
		repository.WarnStartupRecovery(unconfirmed,
			repository.RecoveryCleanupUnconfirmed)
		repository.WarnStartupRecovery(failed,
			repository.RecoveryOrphanFailed)
	}
	if err := repo.ReconcileDeploymentQueues(ctx); err != nil {
		slog.Error("startup recovery: reconcile deployment queues", "err", err)
		return
	}
	pending, err := repo.Queries.ListPendingDeployments(ctx)
	if err != nil {
		slog.Error(
			"startup recovery: list pending deployments failed",
			"err",
			err,
		)
		return
	}
	if len(pending) == 0 {
		return
	}
	slog.Info(
		"startup recovery: re-launching runners for pending deployments",
		"count",
		len(pending),
	)
	for _, d := range pending {
		d := d // capture
		if d.AssignedAgentID.Valid {
			continue
		}
		slog.Info(
			"startup recovery: re-launching",
			"deployment_id",
			d.ID,
			"project",
			d.ProjectName,
			"env",
			d.EnvironmentName,
		)
		go rnr.Run(context.Background(), d.ID, d.ReleaseID, d.EnvironmentID)
	}
}

// minAdminPasswordLen is the recommended minimum. We warn below this but do
// not hard-reject — an operator restoring a known-good password may legitimately
// need to enter a shorter one. Non-empty is the only hard requirement.
const minAdminPasswordLen = 12

// runAdmin implements `durpdeploy admin create --email X --password Y`.
// It opens the same database the server uses (via loadDSNWithLookup), runs migrations
// so a fresh install works without the server having run first, and creates
// an admin user with an argon2id password hash. Returns the process exit code.
//
// ponytail: the CLI runs migrate.Run so a fresh VM can create the admin user
// before the server is started. This couples the CLI to the migrate package,
// which is fine — the CLI owns "bootstrap the DB" semantics.
func runAdmin(args []string) int {
	fs := flag.NewFlagSet("admin", flag.ExitOnError)
	_ = fs.Parse(args) // consumes the leading "admin" already stripped by main

	if fs.NArg() == 0 {
		fmt.Fprintln(
			os.Stderr,
			"Usage: durpdeploy admin <create|queue> ...",
		)
		return 1
	}
	switch fs.Arg(0) {
	case "create":
	case "queue":
		return runAdminQueue(fs.Args()[1:])
	default:
		fmt.Fprintf(
			os.Stderr,
			"unknown admin subcommand %q; use \"create\" or \"queue\"\n",
			fs.Arg(0),
		)
		return 1
	}

	createCmd := flag.NewFlagSet("create", flag.ExitOnError)
	emailPtr := createCmd.String("email", "", "admin email")
	passwordPtr := createCmd.String("password", "", "admin password")
	if err := createCmd.Parse(fs.Args()[1:]); err != nil {
		return 1
	}
	email, password := *emailPtr, *passwordPtr

	// ponytail: strings.Contains(email, "@") is not RFC 5322 but is the right
	// tradeoff for a CLI bootstrap command — full RFC validation belongs at the
	// HTTP boundary, not here. Catches the obvious typos (missing @).
	if email == "" {
		fmt.Fprintln(os.Stderr, "error: --email is required")
		return 1
	}
	if !strings.Contains(email, "@") {
		fmt.Fprintf(
			os.Stderr,
			"error: --email %q does not look like an email (missing '@')\n",
			email,
		)
		return 1
	}
	if password == "" {
		fmt.Fprintln(os.Stderr, "error: --password is required")
		return 1
	}
	if len(password) < minAdminPasswordLen {
		fmt.Fprintf(
			os.Stderr,
			"warning: password is %d chars, shorter than recommended %d; proceeding\n",
			len(password),
			minAdminPasswordLen,
		)
	}

	settings, ok := loadCommandConfig()
	if !ok {
		return 1
	}
	ctx := context.Background()
	dbConn, err := migrate.Run(loadDSNWithLookup(settings.LookupEnv))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: open database: %v\n", err)
		return 1
	}
	defer closeOnExit(dbConn)

	repo := repository.New(dbConn)

	if _, err := repo.Queries.GetUserByEmail(ctx, email); err == nil {
		fmt.Fprintf(os.Stderr, "error: user already exists: %s\n", email)
		return 1
	} else if !errors.Is(err, sql.ErrNoRows) {
		fmt.Fprintf(os.Stderr, "error: lookup user: %v\n", err)
		return 1
	}

	hash, err := auth.HashPassword(password)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: hash password: %v\n", err)
		return 1
	}

	if _, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email:        email,
		PasswordHash: hash,
		Name:         email,
		Role:         "admin",
	}); err != nil {
		fmt.Fprintf(os.Stderr, "error: create user: %v\n", err)
		return 1
	}

	fmt.Printf("Created admin user: %s\n", email)
	return 0
}

// defaultAuditRetentionDays is the fallback retention period for
// `audit prune` when neither --days nor DURPDEPLOY_AUDIT_RETENTION_DAYS is
// set. 180 days keeps roughly half a year of audit history by default.
const defaultAuditRetentionDays = startupconfig.DefaultAuditRetentionDays

// runAudit implements `durpdeploy audit prune [--days N]`.
// It opens the same database the server uses and deletes audit_log rows
// older than the specified retention period. The retention days resolve in
// this order: --days flag (if > 0), DURPDEPLOY_AUDIT_RETENTION_DAYS env (if
// set and > 0), then defaultAuditRetentionDays.
func runAudit(args []string) int {
	fs := flag.NewFlagSet("audit", flag.ExitOnError)
	_ = fs.Parse(args)

	if fs.NArg() == 0 {
		fmt.Fprintln(
			os.Stderr,
			"Usage: durpdeploy audit prune [--days N]   (DURPDEPLOY_AUDIT_RETENTION_DAYS env, default 180)",
		)
		return 1
	}

	if fs.Arg(0) != "prune" {
		fmt.Fprintf(
			os.Stderr,
			"unknown audit subcommand %q; only \"prune\" is supported\n",
			fs.Arg(0),
		)
		return 1
	}

	pruneCmd := flag.NewFlagSet("prune", flag.ExitOnError)
	daysPtr := pruneCmd.Int(
		"days",
		0,
		"retention in days (overrides DURPDEPLOY_AUDIT_RETENTION_DAYS; default 180)",
	)
	if err := pruneCmd.Parse(fs.Args()[1:]); err != nil {
		return 1
	}

	settings, ok := loadCommandConfig()
	if !ok {
		return 1
	}
	days, ok := auditRetentionDays(pruneCmd, *daysPtr, settings.LookupEnv)
	if !ok {
		return 1
	}

	ctx := context.Background()
	dbConn, err := migrate.Run(loadDSNWithLookup(settings.LookupEnv))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: open database: %v\n", err)
		return 1
	}
	defer closeOnExit(dbConn)

	repo := repository.New(dbConn)
	cutoff := time.Now().AddDate(0, 0, -days).Unix()

	if err := repo.Queries.PruneAuditLogs(ctx, cutoff); err != nil {
		fmt.Fprintf(os.Stderr, "error: prune audit logs: %v\n", err)
		return 1
	}

	fmt.Printf(
		"Pruned audit logs older than %d days (cutoff: %s)\n",
		days,
		time.Unix(cutoff, 0).Format(time.RFC3339),
	)
	return 0
}

func auditRetentionDays(
	pruneCmd *flag.FlagSet,
	days int,
	lookup startupconfig.Lookup,
) (int, bool) {
	daysExplicit := false
	pruneCmd.Visit(func(f *flag.Flag) {
		if f.Name == "days" {
			daysExplicit = true
		}
	})
	if days <= 0 {
		if daysExplicit {
			fmt.Fprintln(os.Stderr, "error: --days must be greater than 0")
			return 0, false
		}
		// Fall back to env, then to the hard-coded default.
		if envDays, _ := lookup(
			"DURPDEPLOY_AUDIT_RETENTION_DAYS",
		); envDays != "" {
			n, err := fmt.Sscanf(envDays, "%d", &days)
			if err != nil || n != 1 || days <= 0 {
				fmt.Fprintln(
					os.Stderr,
					"error: DURPDEPLOY_AUDIT_RETENTION_DAYS must be a positive integer",
				)
				return 0, false
			}
		} else {
			days = defaultAuditRetentionDays
		}
	}
	return days, true
}

func parseKeyRotationArgs(args []string) (bool, bool) {
	fs := flag.NewFlagSet("secret-key", flag.ExitOnError)
	plaintext := fs.Bool(
		"plaintext",
		false,
		"treat existing values as unencrypted plaintext (first-time migration to encryption at rest)",
	)
	// flag stops parsing at a positional argument. Accept the documented
	// command-first form as well as the legacy flag-first form.
	flagArgs := args
	if len(args) > 0 && args[0] == "rotate" {
		flagArgs = append([]string{}, args[1:]...)
		flagArgs = append(flagArgs, "rotate")
	}
	if err := fs.Parse(flagArgs); err != nil {
		return false, false
	}

	if fs.NArg() == 0 || fs.Arg(0) != "rotate" {
		fmt.Fprintln(
			os.Stderr,
			"Usage: durpdeploy secret-key rotate [--plaintext]",
		)
		return false, false
	}
	return *plaintext, true
}

// runSecretKey implements `durpdeploy secret-key rotate [--plaintext]`. It
// generates a fresh 32-byte key and re-encrypts all persisted server-key
// ciphertext, including nested TOTP enrollment seeds, with the new key
// inside a single transaction, so a crash mid-rotation
// leaves the DB entirely on the old key, never half-migrated. The new key
// is printed to stdout; the operator must install it (file or env) and
// restart the server before the old key can be discarded. See
// docs/security.md for the full runbook.
//
// --plaintext migrates a pre-P1-2 database whose variables/release_variables
// values were stored unencrypted: it skips the oldBox.Decrypt step and
// treats the stored value itself as the plaintext to encrypt. No oldKey is
// required or loaded in that mode. Populated encrypted-only stores reject it.
func runSecretKey(args []string) int {
	plaintext, ok := parseKeyRotationArgs(args)
	if !ok {
		return 1
	}
	settings, ok := loadCommandConfig()
	if !ok {
		return 1
	}
	oldBox, err := loadRotationBox(plaintext, settings.LookupEnv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	newKey := make([]byte, 32)
	if _, err := rand.Read(newKey); err != nil {
		fmt.Fprintf(os.Stderr, "error: generate new key: %v\n", err)
		return 1
	}
	newBox, err := secret.NewBox(newKey)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	ctx := context.Background()
	dbConn, err := migrate.Run(loadDSNWithLookup(settings.LookupEnv))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: open database: %v\n", err)
		return 1
	}
	defer closeOnExit(dbConn)

	q := db.New(dbConn)

	tx, err := dbConn.BeginTx(ctx, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: begin transaction: %v\n", err)
		return 1
	}
	defer func() {
		repository.LogRollbackError(tx.Rollback())
	}()
	qtx := q.WithTx(tx)
	rotation := secretKeyRotation{
		oldBox:    oldBox,
		newBox:    newBox,
		plaintext: plaintext,
	}

	varCount, err := rotateProjectVariables(ctx, qtx, rotation)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	relVarCount, err := rotateReleaseVariables(ctx, qtx, rotation)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	if err := rotateStoredCredentials(ctx, qtx, rotation); err != nil {
		fmt.Fprintf(
			os.Stderr,
			"error: rotate stored credentials: %v\n",
			err,
		)
		return 1
	}
	if err := tx.Commit(); err != nil {
		fmt.Fprintf(os.Stderr, "error: commit: %v\n", err)
		return 1
	}

	fmt.Printf(
		"Rotated %d variable(s) and %d release variable(s) to a new key.\n",
		varCount, relVarCount,
	)
	fmt.Println()
	fmt.Println("New key (base64) — install it BEFORE restarting the server:")
	fmt.Println(base64.StdEncoding.EncodeToString(newKey))
	fmt.Println()
	fmt.Println("Either write it to /etc/durpdeploy/key (0600, owned by the")
	fmt.Println("durpdeploy user) or set DURPDEPLOY_SECRET_KEY to the value")
	fmt.Println("above, then restart durpdeploy. The old key must not be")
	fmt.Println(
		"reused: every row above was just re-encrypted with the new one.",
	)
	return 0
}

func loadRotationBox(
	plaintext bool,
	lookup startupconfig.Lookup,
) (*secret.Box, error) {
	if plaintext {
		return nil, nil
	}
	key, err := secret.LoadKeyWithLookup(lookup)
	if err != nil {
		return nil, fmt.Errorf("load current secret key: %w", err)
	}
	return secret.NewBox(key)
}

// runTokens implements `durpdeploy tokens create/list/revoke`.
func runTokens(args []string) int {
	fs := flag.NewFlagSet("tokens", flag.ExitOnError)
	_ = fs.Parse(args)

	if fs.NArg() == 0 {
		fmt.Fprintln(
			os.Stderr,
			"Usage: durpdeploy tokens create --user <email> --name <label> | durpdeploy tokens list [--user <email>] | durpdeploy tokens revoke <token_prefix>",
		)
		return 1
	}

	settings, ok := loadCommandConfig()
	if !ok {
		return 1
	}
	ctx := context.Background()
	dbConn, err := migrate.Run(loadDSNWithLookup(settings.LookupEnv))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: open database: %v\n", err)
		return 1
	}
	defer closeOnExit(dbConn)
	repo := repository.New(dbConn)

	switch fs.Arg(0) {
	case "create":
		return createTokenCommand(ctx, repo, fs.Args()[1:])
	case "list":
		return listTokensCommand(ctx, repo, fs.Args()[1:])

	case "revoke":
		if fs.NArg() < 2 {
			fmt.Fprintln(
				os.Stderr,
				"Usage: durpdeploy tokens revoke <token_prefix>",
			)
			return 1
		}
		prefix := fs.Arg(1)

		rows, err := repo.Queries.ListAllApiTokens(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: list tokens: %v\n", err)
			return 1
		}
		var targetID string
		for _, r := range rows {
			if r.TokenPrefix == prefix && !r.RevokedAt.Valid {
				targetID = r.ID
				break
			}
		}
		if targetID == "" {
			fmt.Fprintf(
				os.Stderr,
				"error: no active token with prefix %q\n",
				prefix,
			)
			return 1
		}
		if err := repo.Queries.RevokeApiToken(ctx, targetID); err != nil {
			fmt.Fprintf(os.Stderr, "error: revoke token: %v\n", err)
			return 1
		}
		fmt.Printf("Revoked token with prefix %s\n", prefix)
		return 0

	default:
		fmt.Fprintf(
			os.Stderr,
			"unknown tokens subcommand %q; supported: create, list, revoke\n",
			fs.Arg(0),
		)
		return 1
	}
}

func parseCLIExpiresAt(raw string) (int64, error) {
	trimmed := strings.TrimSpace(raw)
	if unix, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		return unix, nil
	}
	parsed, err := time.Parse(time.RFC3339, trimmed)
	if err != nil {
		return 0, fmt.Errorf("use RFC3339 or Unix seconds")
	}
	return parsed.UTC().Unix(), nil
}

func createTokenCommand(
	ctx context.Context,
	repo *repository.Repository,
	args []string,
) int {
	createCmd := flag.NewFlagSet("tokens create", flag.ExitOnError)
	userEmail := createCmd.String("user", "", "user email")
	name := createCmd.String("name", "", "token name")
	scope := createCmd.String("scope", "", "global, scoped, or execute access")
	role := createCmd.String(
		"role",
		"",
		"viewer, deployer, maintainer, or admin ceiling",
	)
	expiresAtFlag := createCmd.String(
		"expires-at",
		"",
		"expiration timestamp (RFC3339 or Unix seconds; required for execute scope)",
	)
	execCoverage := createCmd.String(
		"execute-coverage",
		"",
		"execute coverage: global, scoped, or pinned",
	)
	execProjects := createCmd.Bool(
		"execute-projects",
		false,
		"allow project deployment execution for execute-scoped tokens",
	)
	execRunbooks := createCmd.Bool(
		"execute-runbooks",
		false,
		"allow runbook execution for execute-scoped tokens",
	)
	var projectIDs []int64
	createCmd.Func(
		"project-id",
		"selected project ID (repeatable)",
		func(value string) error {
			id, err := strconv.ParseInt(value, 10, 64)
			if err != nil || id <= 0 {
				return fmt.Errorf("invalid project ID")
			}
			projectIDs = append(projectIDs, id)
			return nil
		},
	)
	var runbookGrants []repository.TokenRunbookGrant
	createCmd.Func(
		"runbook-grant",
		"pinned runbook grant project_id:environment_id:runbook_id:version_id (repeatable)",
		func(value string) error {
			parts := strings.Split(strings.TrimSpace(value), ":")
			if len(parts) != 4 {
				return fmt.Errorf(
					"expected project_id:environment_id:runbook_id:version_id",
				)
			}
			var ids [4]int64
			for i, p := range parts {
				id, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64)
				if err != nil || id <= 0 {
					return fmt.Errorf("invalid grant ID")
				}
				ids[i] = id
			}
			runbookGrants = append(runbookGrants, repository.TokenRunbookGrant{
				ProjectID:     ids[0],
				EnvironmentID: ids[1],
				RunbookID:     ids[2],
				VersionID:     ids[3],
			})
			return nil
		},
	)
	if err := createCmd.Parse(args); err != nil {
		return 1
	}
	if *userEmail == "" {
		fmt.Fprintln(os.Stderr, "error: --user is required")
		return 1
	}
	if *name == "" {
		fmt.Fprintln(os.Stderr, "error: --name is required")
		return 1
	}

	user, err := repo.Queries.GetUserByEmail(ctx, *userEmail)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fmt.Fprintf(
				os.Stderr,
				"error: user not found: %s\n",
				*userEmail,
			)
			return 1
		}
		fmt.Fprintf(os.Stderr, "error: lookup user: %v\n", err)
		return 1
	}

	requested := repository.TokenScope{
		Scope: *scope, Role: *role, ProjectIDs: projectIDs,
	}
	if strings.TrimSpace(*expiresAtFlag) != "" {
		exp, err := parseCLIExpiresAt(*expiresAtFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: invalid --expires-at: %v\n", err)
			return 1
		}
		requested.ExpiresAt = &exp
	}
	if *scope == repository.TokenScopeExecute || *execCoverage != "" ||
		*execProjects || *execRunbooks || len(runbookGrants) > 0 {
		coverage := *execCoverage
		if coverage == "" {
			if len(runbookGrants) > 0 {
				coverage = repository.ExecuteCoveragePinned
			} else if len(projectIDs) > 0 {
				coverage = repository.ExecuteCoverageScoped
			} else {
				coverage = repository.ExecuteCoverageGlobal
			}
		}
		requested.Scope = repository.TokenScopeExecute
		requested.Execute = &repository.TokenExecutePolicy{
			Coverage:      coverage,
			AllowProjects: *execProjects,
			AllowRunbooks: *execRunbooks ||
				coverage == repository.ExecuteCoveragePinned,
			RunbookGrants: runbookGrants,
		}
	}

	grant, err := repo.ValidateTokenMint(ctx, user, requested)
	if err != nil {
		fmt.Fprintln(
			os.Stderr,
			"error: select a valid scope, role, and accessible projects:",
			err,
		)
		return 1
	}
	full, prefix, hash, err := auth.MintApiToken()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: mint token: %v\n", err)
		return 1
	}

	tx, err := repo.DB.BeginTx(ctx, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: create token: %v\n", err)
		return 1
	}
	defer tx.Rollback() //nolint:errcheck // Commit closes successful writes.
	q := repo.Queries.WithTx(tx)
	id := uuid.NewString()
	row, err := repository.CreateTokenWithScope(
		ctx,
		q,
		db.CreateApiTokenParams{
			ID:          id,
			UserID:      user.ID,
			Name:        *name,
			TokenPrefix: prefix,
			TokenHash:   hash,
			ExpiresAt:   sql.NullInt64{Valid: false},
		},
		grant,
	)
	if err != nil {
		if row.ID == "" {
			fmt.Fprintf(os.Stderr, "error: create token: %v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "error: save token permissions: %v\n", err)
		}
		return 1
	}
	if err := tx.Commit(); err != nil {
		fmt.Fprintf(os.Stderr, "error: commit token: %v\n", err)
		return 1
	}

	fmt.Println(full)
	fmt.Fprintln(
		os.Stderr,
		"warning: this is the only time the plaintext token is shown",
	)
	return 0
}

func listTokensCommand(
	ctx context.Context,
	repo *repository.Repository,
	args []string,
) int {
	fmtTime := func(ts int64) string {
		return time.Unix(ts, 0).Format(time.RFC3339)
	}
	fmtNullTime := func(n sql.NullInt64) string {
		if !n.Valid {
			return ""
		}
		return time.Unix(n.Int64, 0).Format(time.RFC3339)
	}

	listCmd := flag.NewFlagSet("tokens list", flag.ExitOnError)
	userEmail := listCmd.String("user", "", "user email")
	if err := listCmd.Parse(args); err != nil {
		return 1
	}

	if *userEmail != "" {
		user, err := repo.Queries.GetUserByEmail(ctx, *userEmail)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				fmt.Fprintf(
					os.Stderr,
					"error: user not found: %s\n",
					*userEmail,
				)
				return 1
			}
			fmt.Fprintf(os.Stderr, "error: lookup user: %v\n", err)
			return 1
		}
		rows, err := repo.Queries.ListApiTokensByUser(ctx, user.ID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: list tokens: %v\n", err)
			return 1
		}
		fmt.Println(
			"PREFIX\tNAME\tCREATED_AT\tLAST_USED_AT\tEXPIRES_AT\tREVOKED_AT",
		)
		for _, r := range rows {
			fmt.Printf(
				"%s\t%s\t%s\t%s\t%s\t%s\n",
				r.TokenPrefix,
				r.Name,
				fmtTime(r.CreatedAt),
				fmtNullTime(r.LastUsedAt),
				fmtNullTime(r.ExpiresAt),
				fmtNullTime(r.RevokedAt),
			)
		}
		return 0
	}

	rows, err := repo.Queries.ListAllApiTokens(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: list tokens: %v\n", err)
		return 1
	}
	fmt.Println(
		"PREFIX\tNAME\tUSER_EMAIL\tCREATED_AT\tLAST_USED_AT\tEXPIRES_AT\tREVOKED_AT",
	)
	for _, r := range rows {
		fmt.Printf(
			"%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			r.TokenPrefix,
			r.Name,
			r.Email,
			fmtTime(r.CreatedAt),
			fmtNullTime(r.LastUsedAt),
			fmtNullTime(r.ExpiresAt),
			fmtNullTime(r.RevokedAt),
		)
	}
	return 0
}
