package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const metricsTestKey = "sha1:f48dd853820860816c75d54d0f584dc863327a7c" // sha1("test data")

// metricValue reads a counter's value, or a histogram's sample count, from the
// default registry. Series that don't exist yet count as 0.
func metricValue(t *testing.T, name string, labels map[string]string) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	total := 0.0
	for _, mf := range families {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			matched := 0
			for _, lp := range m.GetLabel() {
				if want, ok := labels[lp.GetName()]; ok && want == lp.GetValue() {
					matched++
				}
			}
			if matched == len(labels) {
				total += m.GetCounter().GetValue() + float64(m.GetHistogram().GetSampleCount())
			}
		}
	}
	return total
}

// expectIncrease runs f and checks how much the metric went up by.
func expectIncrease(t *testing.T, name string, labels map[string]string, want float64, f func()) {
	t.Helper()
	before := metricValue(t, name, labels)
	f()
	if got := metricValue(t, name, labels) - before; got != want {
		t.Errorf("%s%v increased by %v, want %v", name, labels, got, want)
	}
}

func statusServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func clusterWithNeighbor(url string) *cluster {
	c := newCluster(newNode("metrics-self", "http://localhost:1", true), "secret", 60)
	n := newNode("metrics-neighbor", url, true)
	n.LastSeen = time.Now()
	c.AddNeighbor(*n)
	return c
}

func Test_Metrics_HTTPRequests(t *testing.T) {
	h := makeHandler("GET /metricstest/{key}/", func(w http.ResponseWriter, r *http.Request, s *site) {
		http.Error(w, "nope", http.StatusNotFound)
	}, &site{})
	labels := map[string]string{"route": "GET /metricstest/{key}/", "method": "get", "code": "404"}
	expectIncrease(t, "cask_http_request_duration_seconds", labels, 1, func() {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/metricstest/abc/", nil))
	})
}

func Test_Metrics_FileLookups(t *testing.T) {
	local := &MockBackendFull{data: map[string][]byte{metricsTestKey: []byte("test data")}}
	tests := []struct {
		result  string
		backend backend
		status  int
	}{
		{"local", local, http.StatusNotFound},
		{"cluster", &MockBackendFull{}, http.StatusOK},
		{"miss", &MockBackendFull{}, http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.result, func(t *testing.T) {
			c := clusterWithNeighbor(statusServer(t, tt.status, "test data").URL)
			s := newSite(c.Myself, c, tt.backend, 1, 1, "secret", 1, 1024, nil)
			req := httptest.NewRequest("GET", "/file/"+metricsTestKey+"/", nil)
			req.SetPathValue("key", metricsTestKey)
			before := metricValue(t, "cask_file_lookups_total", nil)
			expectIncrease(t, "cask_file_lookups_total", map[string]string{"result": tt.result}, 1, func() {
				fileHandler(httptest.NewRecorder(), req, s)
			})
			if got := metricValue(t, "cask_file_lookups_total", nil) - before; got != 1 {
				t.Errorf("one request was counted %v times", got)
			}
		})
	}
}

func Test_Metrics_NodeFailures(t *testing.T) {
	k, _ := keyFromString(metricsTestKey)
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	tests := []struct {
		name string
		url  string
		// expected failures; a 404 only means "don't have it" for reads
		readWant, writeWant float64
	}{
		{"ok", statusServer(t, http.StatusOK, metricsTestKey).URL, 0, 0},
		{"not found", statusServer(t, http.StatusNotFound, "").URL, 0, 1},
		{"server error", statusServer(t, http.StatusInternalServerError, "").URL, 1, 1},
		{"down", down.URL, 1, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := newNode("failing-"+tt.name, tt.url, true)
			labels := func(op string) map[string]string {
				return map[string]string{"node": n.UUID, "operation": op}
			}
			expectIncrease(t, "cask_node_failures_total", labels("retrieve"), tt.readWant, func() {
				_, _ = n.Retrieve(*k, "secret")
			})
			expectIncrease(t, "cask_node_failures_total", labels("check"), tt.readWant, func() {
				_, _ = n.RetrieveInfo(*k, "secret")
			})
			expectIncrease(t, "cask_node_failures_total", labels("write"), tt.writeWant, func() {
				n.AddFile(*k, strings.NewReader("test data"), "secret")
			})
		})
	}
}

func Test_Metrics_Verify(t *testing.T) {
	tests := []struct {
		result   string
		contents string
		status   int
	}{
		{"ok", "test data", http.StatusNotFound},
		{"repaired", "corrupted", http.StatusOK},
		{"failed", "corrupted", http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.result, func(t *testing.T) {
			b := newDiskBackend(t.TempDir() + "/")
			k, _ := keyFromString(metricsTestKey)
			if err := b.Write(*k, io.NopCloser(bytes.NewBufferString(tt.contents))); err != nil {
				t.Fatal(err)
			}
			v := b.NewVerifier(clusterWithNeighbor(statusServer(t, tt.status, "test data").URL))
			expectIncrease(t, "cask_verify_total", map[string]string{"result": tt.result}, 1, func() {
				_ = v.VerifyKey(*k)
			})
		})
	}
}

func Test_Metrics_AAE(t *testing.T) {
	visitor := func(err error) func(string, os.FileInfo, error) error {
		return makeVisitor(func(string, os.FileInfo, error, *cluster, site) error { return err }, nil, site{})
	}
	expectIncrease(t, "cask_aae_failures_total", nil, 0, func() { _ = visitor(nil)("", nil, nil) })
	expectIncrease(t, "cask_aae_failures_total", nil, 1, func() { _ = visitor(errors.New("bad"))("", nil, nil) })
}
