//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type resilienceSample struct {
	Phase       string `json:"phase"`
	Descriptors int    `json:"fds"`
	RSSKiB      int64  `json:"rss_kib"`
	CPUTicks    int64  `json:"cpu_ticks"`
	HealthP95US int64  `json:"health_p95_us"`
}

func readResilienceSample(t *testing.T, phase string) resilienceSample {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal("could not read process descriptor count")
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal("could not read process memory counters")
	}
	var rss int64
	for line := range strings.SplitSeq(string(status), "\n") {
		if raw, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			fields := strings.Fields(raw)
			if len(fields) == 2 && fields[1] == "kB" {
				rss, err = strconv.ParseInt(fields[0], 10, 64)
			}
			break
		}
	}
	if err != nil || rss <= 0 {
		t.Fatal("process RSS measurement is unavailable")
	}
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal("could not read process CPU counters")
	}
	_, counters, found := strings.Cut(string(stat), ") ")
	fields := strings.Fields(counters)
	if !found || len(fields) < 13 {
		t.Fatal("process CPU counters are incomplete")
	}
	user, userErr := strconv.ParseInt(fields[11], 10, 64)
	system, systemErr := strconv.ParseInt(fields[12], 10, 64)
	if userErr != nil || systemErr != nil || user < 0 || system < 0 {
		t.Fatal("process CPU counters are invalid")
	}
	return resilienceSample{
		Phase: phase, Descriptors: len(fds), RSSKiB: rss, CPUTicks: user + system,
	}
}

func measureResilienceHealth(
	t *testing.T,
	srv *httptest.Server,
	phase string,
) resilienceSample {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var timings [10]time.Duration
	for index := range timings {
		start := time.Now()
		if err := requestResilienceHealth(ctx, srv.Client(), srv.URL); err != nil {
			t.Fatalf("%s health probe failed: %v", phase, err)
		}
		timings[index] = time.Since(start)
	}
	srv.Client().CloseIdleConnections()
	sample := readResilienceSample(t, phase)
	slices.Sort(timings[:])
	sample.HealthP95US = timings[len(timings)-1].Microseconds()
	logResilienceSample(t, sample)
	return sample
}

func logResilienceSample(t *testing.T, sample resilienceSample) {
	t.Helper()
	data, err := json.Marshal(sample)
	if err != nil {
		t.Fatal("could not encode resource counters")
	}
	t.Logf("RESILIENCE_RESOURCE %s", data)
}
