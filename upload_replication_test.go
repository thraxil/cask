package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

// uploads to a cluster of 5 nodes, of which the first `down` refuse writes,
// and returns the response and the number of nodes that saved the file
func uploadToCluster(t *testing.T, replication, down int) (postResponse, float64) {
	t.Helper()
	ok := statusServer(t, http.StatusOK, metricsTestKey)
	bad := statusServer(t, http.StatusInternalServerError, "")
	urls := make([]string, 5)
	for i := range urls {
		urls[i] = ok.URL
		if i < down {
			urls[i] = bad.URL
		}
	}
	c := newCluster(newNode("upload-0", urls[0], true), "secret", 60)
	for i, u := range urls[1:] {
		c.AddNeighbor(*newNode(fmt.Sprintf("upload-%d", i+1), u, true))
	}
	s := newSite(c.Myself, c, &MockBackendFull{}, replication, replication, "secret", 1, 1024, nil)

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	part, _ := writer.CreateFormFile("file", "test.txt")
	_, _ = part.Write([]byte("test data"))
	writer.Close()
	req := httptest.NewRequest("POST", "/", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rr := httptest.NewRecorder()

	copies := func() float64 {
		total := 0.0
		for i := 0; i <= len(urls); i++ {
			total += float64(i) * metricValue(t, "cask_uploads_total", map[string]string{"copies": fmt.Sprint(i)})
		}
		return total
	}
	before := copies()
	postFileHandler(rr, req, s)
	var resp postResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp, copies() - before
}

func Test_Upload_Replication(t *testing.T) {
	tests := []struct {
		replication, down int
		copies            float64
		success           bool
	}{
		{1, 0, 1, true},
		{2, 0, 2, true},
		{4, 0, 4, true},
		// too few nodes still succeeds. anti-entropy fills in the rest
		{3, 4, 1, true},
		{3, 5, 0, false},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("replication %d with %d down", tt.replication, tt.down), func(t *testing.T) {
			resp, copies := uploadToCluster(t, tt.replication, tt.down)
			if copies != tt.copies {
				t.Errorf("saved %v copies, want %v", copies, tt.copies)
			}
			if resp.Success != tt.success {
				t.Errorf("success = %v, want %v", resp.Success, tt.success)
			}
		})
	}
}
