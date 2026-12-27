package main

import (
	"fmt"
	"net"
	"net/http"
	"runtime"
	runtimemetrics "runtime/metrics"
	"sync/atomic"
)

// operationNames are the label values of the requests' operations.
var operationNames = [...]string{
	operationGet: "get", operationMultiGet: "multi_get", operationScan: "scan", operationCount: "count",
	operationPut: "put", operationDelete: "delete", operationTransaction: "transaction", operationLease: "lease",
	operationRangeScan: "range_scan", operationRangeDelete: "range_delete", operationSequence: "sequence",
	operationPutReturningPrevious: "put_returning_previous", operationDeleteReturningPrevious: "delete_returning_previous",
	operationHoldSnapshot: "hold_snapshot", operationReleaseSnapshot: "release_snapshot",
	operationSetCredential: "set_credential", operationDeleteCredential: "delete_credential",
	operationListCredentials: "list_credentials", operationDeleteProjectKeys: "delete_project_keys",
	operationStream: "stream", operationStreamSynchronous: "stream_synchronous",
	operationSetCompressionDictionary: "set_compression_dictionary",
}

// statusNames are the label values of the replies' statuses.
var statusNames = [...]string{
	statusOK: "ok", statusRefused: "refused", statusMalformed: "malformed", statusForbidden: "forbidden",
	statusAuthenticationFailed: "authentication_failed", statusUnsupportedVersion: "unsupported_version",
	statusTooLarge: "too_large", statusInvalid: "invalid", statusFailed: "failed", statusReplica: "replica",
	statusTooFewReplicas: "too_few_replicas", statusUnconfirmed: "unconfirmed",
}

// metrics are the server's counts since its start, and the connections that are open now.
type metrics struct {
	requests                [len(operationNames)]atomic.Uint64
	replies                 [len(statusNames)]atomic.Uint64
	connections             atomic.Int64
	commits, commitFailures atomic.Uint64
}

// count counts a request of an operation that the protocol defines.
func (counted *metrics) count(operation byte) { counted.requests[operation].Add(1) }

// writeMetrics answers with the server's metrics in Prometheus's text format.
func (server *server) writeMetrics(response http.ResponseWriter, _ *http.Request) {
	sequence, err := server.committed()
	if err != nil {
		http.Error(response, "The store's state cannot be read.", http.StatusInternalServerError)
		return
	}
	response.Header().Set("Content-Type", "text/plain; version=0.0.4")
	family := func(name, kind, help string) {
		fmt.Fprintf(response, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	single := func(name, kind, help string, value uint64) {
		family(name, kind, help)
		fmt.Fprintf(response, "%s %d\n", name, value)
	}
	family("gologdb_requests_total", "counter", "Request frames by operation.")
	for operation, name := range operationNames {
		if name != "" {
			fmt.Fprintf(response, "gologdb_requests_total{operation=%q} %d\n", name, server.metrics.requests[operation].Load())
		}
	}
	family("gologdb_replies_total", "counter", "Replies by status, those to first frames included.")
	for status, name := range statusNames {
		fmt.Fprintf(response, "gologdb_replies_total{status=%q} %d\n", name, server.metrics.replies[status].Load())
	}
	single("gologdb_commits_total", "counter", "Groups of writes that committed.", server.metrics.commits.Load())
	single("gologdb_commit_failures_total", "counter", "Groups of writes whose commit failed.", server.metrics.commitFailures.Load())
	single("gologdb_sequence", "gauge", "The sequence number of the last commit.", sequence)
	single("gologdb_connections", "gauge", "Open client connections.", uint64(server.metrics.connections.Load()))
	single("gologdb_snapshots", "gauge", "Snapshots that connections hold.", uint64(len(server.snapshots)))
	if acknowledgments := server.acknowledgments.Load(); acknowledgments != nil {
		single("gologdb_replicas_required", "gauge", "Replicas that a write waits for.", uint64(acknowledgments.Required()))
		single("gologdb_replicas_up_to_date", "gauge", "Replicas that are up to date.", uint64(acknowledgments.CountUpToDate()))
	}
	heap := []runtimemetrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	runtimemetrics.Read(heap)
	single("go_memstats_heap_alloc_bytes", "gauge", "Bytes of allocated heap objects.", heap[0].Value.Uint64())
	single("go_goroutines", "gauge", "Goroutines that exist.", uint64(runtime.NumGoroutine()))
}

// serveMetrics answers GET /metrics on listener without end.
func (server *server) serveMetrics(listener net.Listener) error {
	routes := http.NewServeMux()
	routes.HandleFunc("GET /metrics", server.writeMetrics)
	return (&http.Server{Handler: routes, ReadHeaderTimeout: authenticationDeadline, WriteTimeout: defaultStallTimeout, IdleTimeout: idleTimeout}).Serve(listener)
}
