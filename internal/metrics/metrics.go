// Package metrics owns the dedicated Prometheus registry and low-cardinality
// operational instrumentation for the DurpDeploy server.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"durpdeploy/internal/buildinfo"
	"durpdeploy/internal/repository"
)

// SubscriberCounter reports the current number of active SSE log subscribers.
type SubscriberCounter interface {
	SubscriberCount() int
}

// Metrics holds the server's isolated Prometheus registry and instruments.
// All recording methods are nil-receiver safe.
type Metrics struct {
	registry             *prometheus.Registry
	handler              http.Handler
	httpRequests         *prometheus.CounterVec
	httpDuration         *prometheus.HistogramVec
	httpInFlight         prometheus.Gauge
	agentRequests        *prometheus.CounterVec
	agentDuration        *prometheus.HistogramVec
	deploymentsStarted   *prometheus.CounterVec
	deploymentsCompleted *prometheus.CounterVec
	deploymentDuration   *prometheus.HistogramVec
	notifications        *prometheus.CounterVec
	schedulerTicks       *prometheus.CounterVec
	schedulerTriggers    *prometheus.CounterVec
	dbScrapeErrors       prometheus.Counter
}

// New builds an isolated Prometheus registry with standard Go, process,
// database, and DurpDeploy operational collectors.
func New(
	repo *repository.Repository,
	subscribers SubscriberCounter,
) *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		registry: reg,
		httpRequests: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "durpdeploy_http_requests_total",
				Help: "Total HTTP requests served by route, method, and status class.",
			},
			[]string{"method", "route", "status_class"},
		),
		httpDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "durpdeploy_http_request_duration_seconds",
				Help:    "HTTP request duration in seconds by route, method, and status class.",
				Buckets: prometheus.DefBuckets,
			},
			[]string{"method", "route", "status_class"},
		),
		httpInFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "durpdeploy_http_requests_in_flight",
			Help: "Current number of in-flight HTTP requests.",
		}),
		agentRequests: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "durpdeploy_agent_requests_total",
				Help: "Total agent mTLS listener requests by route and status class.",
			},
			[]string{"route", "status_class"},
		),
		agentDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:    "durpdeploy_agent_request_duration_seconds",
				Help:    "Agent mTLS listener request duration in seconds.",
				Buckets: prometheus.DefBuckets,
			},
			[]string{"route", "status_class"},
		),
		deploymentsStarted: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "durpdeploy_deployments_started_total",
				Help: "Total deployments and runbooks started by kind and operation.",
			},
			[]string{"kind", "operation"},
		),
		deploymentsCompleted: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "durpdeploy_deployments_completed_total",
				Help: "Total deployments and runbooks completed by kind, operation, and terminal status.",
			},
			[]string{"kind", "operation", "status"},
		),
		deploymentDuration: prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name: "durpdeploy_deployment_duration_seconds",
				Help: "Deployment and runbook execution duration in seconds.",
				Buckets: []float64{
					0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600, 1800, 3600,
				},
			},
			[]string{"kind", "operation", "status"},
		),
		notifications: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "durpdeploy_notifications_total",
				Help: "Total notification delivery attempts by notifier and outcome.",
			},
			[]string{"notifier", "outcome"},
		),
		schedulerTicks: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "durpdeploy_scheduler_ticks_total",
				Help: "Total scheduler evaluation ticks by outcome.",
			},
			[]string{"outcome"},
		),
		schedulerTriggers: prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "durpdeploy_scheduler_triggers_total",
				Help: "Total scheduled deployment and runbook evaluations by kind and outcome.",
			},
			[]string{"kind", "outcome"},
		),
		dbScrapeErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "durpdeploy_metrics_db_scrape_errors_total",
			Help: "Total database query failures while scraping operational gauges.",
		}),
	}

	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.httpRequests,
		m.httpDuration,
		m.httpInFlight,
		m.agentRequests,
		m.agentDuration,
		m.deploymentsStarted,
		m.deploymentsCompleted,
		m.deploymentDuration,
		m.notifications,
		m.schedulerTicks,
		m.schedulerTriggers,
		m.dbScrapeErrors,
	)

	info := buildinfo.Current()
	buildInfoGauge := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "durpdeploy_build_info",
		Help: "Build metadata for the running DurpDeploy server.",
		ConstLabels: prometheus.Labels{
			"version":      info.Version,
			"commit":       info.Commit,
			"build_number": info.BuildNumber,
		},
	})
	buildInfoGauge.Set(1)
	reg.MustRegister(buildInfoGauge)

	if subscribers != nil {
		reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "durpdeploy_log_stream_subscribers",
			Help: "Current number of active SSE live-log subscribers.",
		}, func() float64 {
			return float64(subscribers.SubscriberCount())
		}))
	}

	if repo != nil {
		if repo.DB != nil {
			reg.MustRegister(
				collectors.NewDBStatsCollector(repo.DB, "durpdeploy"),
			)
		}
		reg.MustRegister(newDBStateCollector(repo, m.dbScrapeErrors))
		repo.SetDeploymentMetricsObserver(
			m.RecordDeploymentStarted,
			m.RecordDeploymentCompleted,
		)
	}

	m.handler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	return m
}

// Handler returns the Prometheus HTTP exposition handler.
func (m *Metrics) Handler() http.Handler {
	if m == nil || m.handler == nil {
		return http.NotFoundHandler()
	}
	return m.handler
}

// RecordDeploymentStarted increments the deployment start counter.
func (m *Metrics) RecordDeploymentStarted(kind, operation string) {
	if m == nil {
		return
	}
	m.deploymentsStarted.WithLabelValues(
		normalizeKind(kind),
		normalizeOperation(operation),
	).Inc()
}

// RecordDeploymentCompleted records a deployment's terminal status and duration.
func (m *Metrics) RecordDeploymentCompleted(
	kind, operation, status string,
	duration time.Duration,
) {
	if m == nil {
		return
	}
	k := normalizeKind(kind)
	op := normalizeOperation(operation)
	st := normalizeTerminalStatus(status)
	m.deploymentsCompleted.WithLabelValues(k, op, st).Inc()
	if duration >= 0 {
		m.deploymentDuration.WithLabelValues(k, op, st).
			Observe(duration.Seconds())
	}
}

// RecordNotification increments the notification delivery counter.
func (m *Metrics) RecordNotification(notifier, outcome string) {
	if m == nil {
		return
	}
	m.notifications.WithLabelValues(
		normalizeNotifier(notifier),
		normalizeNotificationOutcome(outcome),
	).Inc()
}

// RecordSchedulerTick increments the scheduler tick counter.
func (m *Metrics) RecordSchedulerTick(outcome string) {
	if m == nil {
		return
	}
	if outcome != "ok" && outcome != "error" {
		outcome = "error"
	}
	m.schedulerTicks.WithLabelValues(outcome).Inc()
}

// RecordSchedulerTrigger increments the scheduled trigger evaluation counter.
func (m *Metrics) RecordSchedulerTrigger(kind, outcome string) {
	if m == nil {
		return
	}
	m.schedulerTriggers.WithLabelValues(
		normalizeKind(kind),
		normalizeSchedulerOutcome(outcome),
	).Inc()
}

func normalizeKind(kind string) string {
	switch kind {
	case "", "deployment":
		return "deployment"
	case "runbook":
		return "runbook"
	default:
		return "other"
	}
}

func normalizeOperation(op string) string {
	switch op {
	case "", "script":
		return "script"
	case repository.ArgoSyncOperation:
		return repository.ArgoSyncOperation
	default:
		return "other"
	}
}

func normalizeTerminalStatus(status string) string {
	switch status {
	case "succeeded",
		"failed",
		"cancelled",
		"rejected",
		"expired",
		"cleanup_unconfirmed":
		return status
	default:
		return "other"
	}
}

func normalizeNotifier(name string) string {
	switch name {
	case "slack", "email", "gotify", "discord":
		return name
	default:
		return "other"
	}
}

func normalizeNotificationOutcome(outcome string) string {
	switch outcome {
	case "ok", "skipped", "failed", "plaintext_warning":
		return outcome
	default:
		return "other"
	}
}

func normalizeSchedulerOutcome(outcome string) string {
	switch outcome {
	case "triggered", "skipped", "parked", "disabled", "error":
		return outcome
	default:
		return "other"
	}
}
