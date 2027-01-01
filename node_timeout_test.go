package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// a node that accepts requests and then hangs, after first sending `partial`
func hungServer(t *testing.T, partial string) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if partial != "" {
			_, _ = io.WriteString(w, partial)
			w.(http.Flusher).Flush()
		}
		<-release
	}))
	t.Cleanup(func() {
		close(release)
		ts.Close()
	})
	return ts
}

func setTimeout(t *testing.T, timeout *time.Duration, d time.Duration) {
	t.Helper()
	old := *timeout
	*timeout = d
	t.Cleanup(func() { *timeout = old })
}

// fails the test, rather than hanging it, if f doesn't return
func returnsSoon(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("still waiting for the hung node after 2s")
	}
}

func Test_Retrieve_HungNode(t *testing.T) {
	k, _ := keyFromString(metricsTestKey)
	for name, partial := range map[string]string{"no answer": "", "stops partway": "test"} {
		t.Run(name, func(t *testing.T) {
			setTimeout(t, &downloadStallTimeout, 100*time.Millisecond)
			n := newNode("hung", hungServer(t, partial).URL, true)
			returnsSoon(t, func() {
				if b, err := n.Retrieve(*k, "secret"); err == nil {
					t.Errorf("expected an error, got %q", b)
				}
			})
		})
	}
}

// a slow download is fine, as long as it keeps going
func Test_Retrieve_SlowButSteady(t *testing.T) {
	setTimeout(t, &downloadStallTimeout, 300*time.Millisecond)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 6 {
			_, _ = io.WriteString(w, "x")
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	}))
	defer ts.Close()
	k, _ := keyFromString(metricsTestKey)
	b, err := newNode("slow", ts.URL, true).Retrieve(*k, "secret")
	if err != nil || string(b) != "xxxxxx" {
		t.Errorf("got %q, %v", b, err)
	}
}

func Test_Retrieve_Truncated(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "test")
	}))
	defer ts.Close()
	k, _ := keyFromString(metricsTestKey)
	if b, err := newNode("truncated", ts.URL, true).Retrieve(*k, "secret"); err == nil {
		t.Errorf("expected an error for a truncated file, got %q", b)
	}
}

func Test_AddFile_HungNode(t *testing.T) {
	setTimeout(t, &uploadBaseTimeout, 100*time.Millisecond)
	k, _ := keyFromString(metricsTestKey)
	n := newNode("hung", hungServer(t, "").URL, true)
	returnsSoon(t, func() {
		if n.AddFile(*k, strings.NewReader("test data"), "secret") {
			t.Error("AddFile should have failed")
		}
	})
}

func Test_uploadTimeout(t *testing.T) {
	if got := uploadTimeout(0); got != uploadBaseTimeout {
		t.Errorf("empty file: got %v, want %v", got, uploadBaseTimeout)
	}
	if got, want := uploadTimeout(100*1000*1000), uploadBaseTimeout+100*time.Second; got != want {
		t.Errorf("100MB file: got %v, want %v", got, want)
	}
}

func Test_Cluster_Retrieve_TriesFailedNodesLast(t *testing.T) {
	var failing, good, missing atomic.Int32
	count := func(c *atomic.Int32, status int) string {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c.Add(1)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "test data")
		}))
		t.Cleanup(ts.Close)
		return ts.URL
	}
	k, _ := keyFromString(metricsTestKey)
	c := newCluster(newNode("self", "http://localhost:1", true), "secret", 60)
	urls := map[string]string{
		"a": count(&failing, http.StatusInternalServerError),
		"b": count(&missing, http.StatusNotFound),
		"c": count(&good, http.StatusOK),
	}
	// give the roles out by read order, so that the good node comes last
	for id := range urls {
		c.AddNeighbor(*newNode(id, "", true))
	}
	roles := []string{"a", "b", "c"}
	i := 0
	order := c.ReadOrder(k.String())
	for _, n := range order {
		if n.UUID != "self" {
			c.AddNeighbor(*newNode(n.UUID, urls[roles[i]], true))
			i++
		}
	}

	for range 3 {
		b, err := c.Retrieve(*k)
		if err != nil || !bytes.Equal(b, []byte("test data")) {
			t.Fatalf("got %q, %v", b, err)
		}
	}
	if got := failing.Load(); got != 1 {
		t.Errorf("the failing node was asked %d times, want 1", got)
	}
	// not having the file isn't a failure, so its turn stays the same
	if got := missing.Load(); got != 3 {
		t.Errorf("the node without the file was asked %d times, want 3", got)
	}
	// placement of files must not change because of a failed read
	for i, n := range c.ReadOrder(k.String()) {
		if n.UUID != order[i].UUID {
			t.Error("ReadOrder changed")
		}
	}
	for _, n := range c.GetNeighbors() {
		if !n.Writeable {
			t.Errorf("%s became read-only", n.UUID)
		}
	}
}

// it may be the only one with the file
func Test_Cluster_Retrieve_StillTriesFailedNodes(t *testing.T) {
	c := clusterWithNeighbor(statusServer(t, http.StatusOK, "test data").URL)
	c.ReadFailed(c.GetNeighbors()[0])
	k, _ := keyFromString(metricsTestKey)
	if b, err := c.Retrieve(*k); err != nil {
		t.Errorf("got %q, %v", b, err)
	}
}
