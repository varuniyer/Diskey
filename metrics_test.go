package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTheMetricsCountRequestsAndReplies(t *testing.T) {
	runningServer, address := startServer(t, nil, keepLimits)
	client := newProject(t, address, nil, "one")
	client.must(t, statusOK, putRequest("a", "v"))
	client.must(t, statusOK, getRequest("a"))
	client.must(t, statusOK, getRequest("a"))
	client.must(t, statusOK, []byte{operationHoldSnapshot})
	response := httptest.NewRecorder()
	runningServer.writeMetrics(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body, err := io.ReadAll(response.Result().Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		`gologdb_requests_total{operation="get"} 2`, `gologdb_requests_total{operation="put"} 1`,
		`gologdb_requests_total{operation="set_credential"} 1`, `gologdb_replies_total{status="invalid"} 0`,
		"gologdb_commits_total 2", "gologdb_sequence 2", "gologdb_snapshots 1",
	} {
		if !strings.Contains(string(body), "\n"+line+"\n") {
			t.Errorf("the metrics lack %q in:\n%s", line, body)
		}
	}
}
