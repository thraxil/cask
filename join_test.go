package main

import (
	"bytes"
	"log"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/memberlist"
)

func Test_joinHandler_DoesNotLogSecret(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	s := &site{Cluster: &cluster{secret: "correct-secret"}}
	req := httptest.NewRequest("POST", "/join/?url=localhost:1234&secret=corect-secret", nil)
	joinHandler(httptest.NewRecorder(), req, s)

	if !strings.Contains(buf.String(), "unauthorized join attempt") {
		t.Errorf("the attempt was not logged: %q", buf.String())
	}
	if strings.Contains(buf.String(), "corect-secret") {
		t.Errorf("the submitted secret was logged: %q", buf.String())
	}
}

// Gossip starts as soon as the first neighbor answers, which can be well
// before the last one does. A panic there happens in a memberlist goroutine,
// so it takes down the whole test run.
func Test_startMemberList_SlowNeighbor(t *testing.T) {
	conf := memberlist.DefaultLocalConfig()
	conf.Name = "slow-neighbor-test-peer"
	conf.BindAddr = "127.0.0.1"
	conf.BindPort = 0
	peer, err := memberlist.Create(conf)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Shutdown() }()

	// accepts connections (in the kernel's backlog) but never answers
	stalled, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()

	c := newCluster(newNode("testuuid", "http://localhost:1000", true), "secret", 60)
	neighbors := peer.LocalNode().Address() + "," + stalled.Addr().String()
	if err := startMemberList(c, config{Neighbors: neighbors}); err != nil {
		t.Fatal(err)
	}
	_ = mlist.Shutdown()
}
