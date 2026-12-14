package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

const dbScrapeTimeout = 2 * time.Second

var activeDeploymentStatuses = []string{
	"queued",
	"pending",
	"running",
	"publishing_artifact",
	"pending_approval",
	"awaiting_artifact_approval",
}

var agentStatuses = []string{
	"online",
	"stale",
	"offline",
	"draining",
	"disabled",
	"pending",
	"revoked",
	"unknown",
}

// dbStateCollector queries lightweight aggregate counts during Prometheus
// scrapes so gauge values stay accurate without background polling loops.
type dbStateCollector struct {
	repo       *repository.Repository
	activeDesc *prometheus.Desc
	agentsDesc *prometheus.Desc
	scrapeErrs prometheus.Counter
}

func newDBStateCollector(
	repo *repository.Repository,
	scrapeErrs prometheus.Counter,
) *dbStateCollector {
	return &dbStateCollector{
		repo: repo,
		activeDesc: prometheus.NewDesc(
			"durpdeploy_deployments_active",
			"Current count of non-terminal deployments by status.",
			[]string{"status"},
			nil,
		),
		agentsDesc: prometheus.NewDesc(
			"durpdeploy_agents",
			"Current count of registered remote agents by operational status.",
			[]string{"status"},
			nil,
		),
		scrapeErrs: scrapeErrs,
	}
}

func (c *dbStateCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.activeDesc
	ch <- c.agentsDesc
}

func (c *dbStateCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), dbScrapeTimeout)
	defer cancel()

	c.collectDeployments(ctx, ch)
	c.collectAgents(ctx, ch)
}

func (c *dbStateCollector) collectDeployments(
	ctx context.Context,
	ch chan<- prometheus.Metric,
) {
	rows, err := c.repo.Queries.CountActiveDeploymentsByStatus(ctx)
	if err != nil {
		c.scrapeErrs.Inc()
		return
	}
	counts := make(map[string]int64, len(activeDeploymentStatuses))
	for _, row := range rows {
		counts[row.Status] = row.Count
	}
	for _, status := range activeDeploymentStatuses {
		ch <- prometheus.MustNewConstMetric(
			c.activeDesc,
			prometheus.GaugeValue,
			float64(counts[status]),
			status,
		)
	}
}

func (c *dbStateCollector) collectAgents(
	ctx context.Context,
	ch chan<- prometheus.Metric,
) {
	now, agents, baselines, err := c.repo.AgentHealthSnapshot(ctx)
	if err != nil {
		c.scrapeErrs.Inc()
		return
	}
	counts := make(map[string]int64, len(agentStatuses))
	for _, agent := range agents {
		counts[classifyAgentStatus(agent, now, baselines[agent.ID])]++
	}
	for _, status := range agentStatuses {
		ch <- prometheus.MustNewConstMetric(
			c.agentsDesc,
			prometheus.GaugeValue,
			float64(counts[status]),
			status,
		)
	}
}

func classifyAgentStatus(agent db.Agent, now, baseline int64) string {
	switch agent.Status {
	case "pending", "disabled", "revoked":
		return agent.Status
	case "active":
		if agent.Draining != 0 {
			return "draining"
		}
		switch repository.AgentHealthAt(agent, now, baseline) {
		case "healthy":
			return "online"
		case "stale":
			return "stale"
		case "offline":
			return "offline"
		default:
			return "unknown"
		}
	default:
		return "unknown"
	}
}
