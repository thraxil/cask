package main

import (
	"os"
	"testing"

	"github.com/kelseyhightower/envconfig"
)

func Test_updateFreeSpaceStatus_ConfiguredReadOnly(t *testing.T) {
	n := newNode("testuuid", "http://localhost:1000", false)
	for _, free := range []uint64{2000, 500, 2000} {
		n.updateFreeSpaceStatus(1000, MockBackend{freeSpace: free})
		if n.Writeable {
			t.Errorf("read-only node became writeable with %d bytes free", free)
		}
		if got := metricValue(t, "cask_node_writeable", nil); got != 0 {
			t.Errorf("cask_node_writeable = %v, want 0", got)
		}
	}
}

func Test_Config_Writeable(t *testing.T) {
	tests := []struct {
		name  string
		value string
		set   bool
		want  bool
	}{
		{"unset", "", false, true},
		{"true", "true", true, true},
		{"false", "false", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CASK_WRITEABLE", tt.value) // restores the old value afterwards
			if !tt.set {
				os.Unsetenv("CASK_WRITEABLE")
			}
			var c config
			if err := envconfig.Process("cask", &c); err != nil {
				t.Fatal(err)
			}
			if c.Writeable != tt.want {
				t.Errorf("Writeable = %v, want %v", c.Writeable, tt.want)
			}
		})
	}
}
