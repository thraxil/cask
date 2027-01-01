package main

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	// the histogram's _count series doubles as a request counter
	httpRequestDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "cask_http_request_duration_seconds",
		Help: "Time taken to serve HTTP requests",
	}, []string{"route", "method", "code"})

	fileLookups = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "cask_file_lookups_total",
		Help: "File requests by where the file was found: local, cluster (fetched from another node), or miss",
	}, []string{"result"})

	nodeFailures = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "cask_node_failures_total",
		Help: "Failed requests to a node by operation: retrieve, check, or write",
	}, []string{"node", "operation"})

	verifications = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "cask_verify_total",
		Help: "Local file integrity checks (AAE and read-repair) by result: ok, repaired, or failed",
	}, []string{"result"})

	aaeFilesChecked = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "cask_aae_files_checked_total",
		Help: "Files visited by active anti-entropy",
	})
	aaeFailures = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "cask_aae_failures_total",
		Help: "Active anti-entropy visits that ended in an error",
	})
)

func init() {
	prometheus.MustRegister(
		httpRequestDuration,
		fileLookups,
		nodeFailures,
		verifications,
		aaeFilesChecked,
		aaeFailures,
	)

	// start known series at zero so that rates and ratios work
	// before the first event of each kind
	for _, result := range []string{"local", "cluster", "miss"} {
		fileLookups.WithLabelValues(result)
	}
	for _, result := range []string{"ok", "repaired", "failed"} {
		verifications.WithLabelValues(result)
	}
}

// instrumentHandler records timings labelled with the route pattern rather
// than the URL, which would create a new series for every key.
func instrumentHandler(pattern string, h http.Handler) http.HandlerFunc {
	return promhttp.InstrumentHandlerDuration(
		httpRequestDuration.MustCurryWith(prometheus.Labels{"route": pattern}), h)
}
