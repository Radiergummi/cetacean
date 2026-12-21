package metrics

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Registry is a custom Prometheus registry for Cetacean's own metrics.
var Registry = prometheus.NewRegistry()

var (
	httpRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "cetacean_http_requests_total",
			Help: "Total number of HTTP requests.",
		},
		[]string{"method", "handler", "status"},
	)

	httpRequestDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "cetacean_http_request_duration_seconds",
			Help:    "Duration of HTTP requests in seconds.",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"method", "handler"},
	)

	httpRequestSizeBytes = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "cetacean_http_request_size_bytes",
			Help:    "Size of HTTP requests in bytes.",
			Buckets: prometheus.ExponentialBuckets(64, 4, 8),
		},
		[]string{"method", "handler"},
	)

	httpResponseSizeBytes = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "cetacean_http_response_size_bytes",
			Help:    "Size of HTTP responses in bytes.",
			Buckets: prometheus.ExponentialBuckets(64, 4, 8),
		},
		[]string{"method", "handler"},
	)

	// SSE metrics.
	sseConnectionsActive = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "cetacean_sse_connections_active",
			Help: "Number of active SSE connections.",
		},
	)

	sseEventsBroadcastTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "cetacean_sse_events_broadcast_total",
			Help: "Total number of SSE events broadcast.",
		},
	)

	sseEventsDroppedTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "cetacean_sse_events_dropped_total",
			Help: "Total number of SSE events dropped because the broadcaster inbox was full.",
		},
	)

	sseClientEventsDroppedTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "cetacean_sse_client_events_dropped_total",
			Help: "Total number of SSE events dropped because an individual client could not keep up. A non-zero rate signals a slow consumer that may silently miss updates.",
		},
	)

	// Cache metrics.
	cacheResources = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "cetacean_cache_resources",
			Help: "Number of cached resources by type.",
		},
		[]string{"type"},
	)

	cacheSyncDurationSeconds = prometheus.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "cetacean_cache_sync_duration_seconds",
			Help:    "Duration of cache sync operations in seconds.",
			Buckets: prometheus.DefBuckets,
		},
	)

	// Watcher metrics.
	watcherConnected = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "cetacean_watcher_connected",
			Help: "Whether the Docker event stream is currently connected (1) or retrying (0).",
		},
	)

	resourceLastAttempt = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "cetacean_resource_last_attempt_timestamp_seconds",
		Help: "Unix timestamp of the last completed reconciliation attempt by resource.",
	}, []string{"resource"})
	resourceLastSuccess = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "cetacean_resource_last_success_timestamp_seconds",
		Help: "Unix timestamp of the last applied cluster-wide list, zero if unknown.",
	}, []string{"resource"})
	resourceSyncOK = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "cetacean_resource_sync_success",
		Help: "Whether the last cluster-wide list was applied (1) or failed (0).",
	}, []string{"resource"})

	cacheLastSyncTimestampSeconds = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "cetacean_cache_last_sync_timestamp_seconds",
			Help: "Unix timestamp of the last successful full sync with the Docker API.",
		},
	)

	cacheSyncFailuresTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "cetacean_cache_sync_failures_total",
			Help: "Total number of full syncs that failed against the Docker API.",
		},
	)

	cacheMutationsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "cetacean_cache_mutations_total",
			Help: "Total number of cache mutations.",
		},
		[]string{"type", "action"},
	)

	// Prometheus proxy metrics.
	prometheusRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "cetacean_prometheus_requests_total",
			Help: "Total number of Prometheus proxy requests.",
		},
		[]string{"status"},
	)

	prometheusRequestDurationSeconds = prometheus.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "cetacean_prometheus_request_duration_seconds",
			Help:    "Duration of Prometheus proxy requests in seconds.",
			Buckets: prometheus.DefBuckets,
		},
	)

	// Recommendation metrics.
	recommendationsCheckDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "cetacean_recommendations_check_duration_seconds",
			Help:    "Duration of recommendation checker runs in seconds.",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"checker"},
	)

	recommendationsTotal = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "cetacean_recommendations_total",
			Help: "Number of active recommendations by severity.",
		},
		[]string{"severity"},
	)
)

func init() {
	Registry.MustRegister(httpRequestsTotal)
	Registry.MustRegister(httpRequestDurationSeconds)
	Registry.MustRegister(httpRequestSizeBytes)
	Registry.MustRegister(httpResponseSizeBytes)
	Registry.MustRegister(sseConnectionsActive)
	Registry.MustRegister(sseEventsBroadcastTotal)
	Registry.MustRegister(sseEventsDroppedTotal)
	Registry.MustRegister(sseClientEventsDroppedTotal)
	Registry.MustRegister(cacheResources)
	Registry.MustRegister(cacheSyncDurationSeconds)
	Registry.MustRegister(watcherConnected)
	Registry.MustRegister(resourceLastAttempt, resourceLastSuccess, resourceSyncOK)
	Registry.MustRegister(cacheLastSyncTimestampSeconds)
	Registry.MustRegister(cacheSyncFailuresTotal)
	Registry.MustRegister(cacheMutationsTotal)
	Registry.MustRegister(prometheusRequestsTotal)
	Registry.MustRegister(prometheusRequestDurationSeconds)
	Registry.MustRegister(recommendationsCheckDurationSeconds)
	Registry.MustRegister(recommendationsTotal)
}

// RecordHTTPRequest records metrics for a completed HTTP request.
func RecordHTTPRequest(
	handler, method string,
	status int,
	durationSeconds float64,
	requestBytes, responseBytes int64,
) {
	httpRequestsTotal.WithLabelValues(method, handler, strconv.Itoa(status)).Inc()
	httpRequestDurationSeconds.WithLabelValues(method, handler).Observe(durationSeconds)
	httpRequestSizeBytes.WithLabelValues(method, handler).Observe(float64(requestBytes))
	httpResponseSizeBytes.WithLabelValues(method, handler).Observe(float64(responseBytes))
}

// RecordSSEConnect increments the active SSE connection gauge.
func RecordSSEConnect() {
	sseConnectionsActive.Inc()
}

// RecordSSEDisconnect decrements the active SSE connection gauge.
func RecordSSEDisconnect() {
	sseConnectionsActive.Dec()
}

// RecordSSEBroadcast increments the SSE events broadcast counter.
func RecordSSEBroadcast() {
	sseEventsBroadcastTotal.Inc()
}

// RecordSSEDrop increments the SSE events dropped counter (broadcaster inbox full).
func RecordSSEDrop() {
	sseEventsDroppedTotal.Inc()
}

// RecordSSEClientDrop increments the per-client SSE drop counter. Bumped when
// a connected client is too slow to drain its event channel.
func RecordSSEClientDrop() {
	sseClientEventsDroppedTotal.Inc()
}

// SetCacheResources sets the number of cached resources for a given type.
func SetCacheResources(resourceType string, count int) {
	cacheResources.WithLabelValues(resourceType).Set(float64(count))
}

// ObserveSyncDuration records the duration of a cache sync operation.
func ObserveSyncDuration(seconds float64) {
	cacheSyncDurationSeconds.Observe(seconds)
}

// SetWatcherConnected records whether the Docker event stream is established.
func SetWatcherConnected(connected bool) {
	if connected {
		watcherConnected.Set(1)

		return
	}

	watcherConnected.Set(0)
}

// RecordSyncSuccess stamps the time of a full sync that updated every list.
func RecordSyncSuccess(at time.Time) {
	cacheLastSyncTimestampSeconds.Set(float64(at.Unix()))
}

// RecordSyncFailure counts a full sync that missed at least one list.
func RecordSyncFailure() {
	cacheSyncFailuresTotal.Inc()
}

// RecordCacheMutation increments the cache mutation counter for a given type and action.
func RecordCacheMutation(resourceType, action string) {
	cacheMutationsTotal.WithLabelValues(resourceType, action).Inc()
}

// RecordPrometheusRequest records metrics for a Prometheus proxy request.
func RecordPrometheusRequest(status int, durationSeconds float64) {
	prometheusRequestsTotal.WithLabelValues(strconv.Itoa(status)).Inc()
	prometheusRequestDurationSeconds.Observe(durationSeconds)
}

// ObserveRecommendationCheck records the duration of a recommendation checker run.
func ObserveRecommendationCheck(checker string, durationSeconds float64) {
	recommendationsCheckDurationSeconds.WithLabelValues(checker).Observe(durationSeconds)
}

// SetRecommendationCounts sets the number of active recommendations by severity.
func SetRecommendationCounts(critical, warning, info int) {
	recommendationsTotal.WithLabelValues("critical").Set(float64(critical))
	recommendationsTotal.WithLabelValues("warning").Set(float64(warning))
	recommendationsTotal.WithLabelValues("info").Set(float64(info))
}

// Handler returns an http.Handler that serves metrics from the custom registry.
func Handler() http.Handler {
	return promhttp.HandlerFor(Registry, promhttp.HandlerOpts{})
}

// RecordResourceSync only accepts the fixed resource names from the watcher.
func RecordResourceSync(name string, attempt, success time.Time, ok bool) {
	resourceLastAttempt.WithLabelValues(name).Set(float64(attempt.Unix()))
	var stamp float64
	if !success.IsZero() {
		stamp = float64(success.Unix())
	}
	resourceLastSuccess.WithLabelValues(name).Set(stamp)
	var value float64
	if ok {
		value = 1
	}
	resourceSyncOK.WithLabelValues(name).Set(value)
}
