package main

import (
	"os"
	"testing"
	"time"
)

func Test_VerifyKey_Unreadable(t *testing.T) {
	k, _ := keyFromString(metricsTestKey)
	tests := []struct {
		name  string
		setup func(t *testing.T, path string)
	}{
		{"missing", func(t *testing.T, path string) {}},
		// a directory can be opened, but reading it fails
		{"read error", func(t *testing.T, path string) {
			if err := os.MkdirAll(path, 0755); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newDiskBackend(t.TempDir() + "/")
			tt.setup(t, b.Root+k.Algorithm+"/"+k.AsPath()+"/data")
			v := b.NewVerifier(newCluster(newNode("testuuid", "http://localhost:1", true), "secret", 60))

			result := make(chan error, 1)
			go func() { result <- v.VerifyKey(*k) }()
			select {
			case err := <-result:
				if err == nil {
					t.Error("expected an error")
				}
			case <-time.After(2 * time.Second):
				t.Error("VerifyKey did not return")
			}
		})
	}
}
