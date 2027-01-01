package main

import "testing"

func Test_S3_StaysWriteable(t *testing.T) {
	const defaultKeepFree = 10 * 1024 * 1024 * 1024
	for _, writeable := range []bool{true, false} {
		n := newNode("testuuid", "http://localhost:1000", writeable)
		n.updateFreeSpaceStatus(defaultKeepFree, &s3Backend{})
		if n.Writeable != writeable {
			t.Errorf("node configured with writeable=%v became %v", writeable, n.Writeable)
		}
		want := 0.0
		if writeable {
			want = 1
		}
		if got := metricValue(t, "cask_node_writeable", nil); got != want {
			t.Errorf("cask_node_writeable = %v, want %v", got, want)
		}
	}
}
