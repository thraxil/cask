package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// a node with a busy disk can take over a second to look for a file
func Test_RetrieveInfo_SlowNode(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1500 * time.Millisecond)
	}))
	defer ts.Close()

	k, _ := keyFromString(metricsTestKey)
	n := newNode("slow-node", ts.URL, true)
	found, err := n.RetrieveInfo(*k, "secret")
	if !found || err != nil {
		t.Errorf("RetrieveInfo = %v, %v, want true, nil", found, err)
	}
}
