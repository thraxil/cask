package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/thraxil/randwalk"
)

func TestVisitSleeps(t *testing.T) {
	tmpdir, err := os.MkdirTemp("", "disk_backend_aae_test")
	if err != nil {
		t.Fatalf("Failed to create temporary directory: %v", err)
	}
	defer os.RemoveAll(tmpdir)

	backend := newDiskBackend(tmpdir + "/")
	key, _ := keyFromString("sha1:f48dd853820860816c75d54d0f58d47663456009")
	data := []byte("test data")
	err = backend.Write(*key, io.NopCloser(bytes.NewReader(data)))
	if err != nil {
		t.Fatalf("Write failed: %v", err)
	}

	path := backend.Root + key.Algorithm + "/" + key.AsPath() + "/data"
	f, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}

	n := newNode("local", "http://localhost:8080", true)
	c := newCluster(n, "test_secret", 10)
	s := site{
		Node:        n,
		Cluster:     c,
		Backend:     backend,
		AAEInterval: 1,
	}
	s.verifier = backend.NewVerifier(c)
	s.rebalancer = newRebalancer(c, s)

	start := time.Now()
	expectIncrease(t, "cask_aae_files_checked_total", nil, 1, func() {
		_ = visit(path, f, nil, c, s)
	})
	elapsed := time.Since(start)

	if elapsed < 1*time.Second {
		t.Errorf("visit took %v, expected at least 1s", elapsed)
	}
}

func Test_AAE_ErrorsDoNotEndPass(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(root+"/"+name, nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	visited := 0
	visitor := makeVisitor(func(string, os.FileInfo, error, *cluster, site) error {
		visited++
		return errors.New("unrepairable file")
	}, nil, site{})

	expectIncrease(t, "cask_aae_failures_total", nil, 4, func() {
		if err := randwalk.Walk(root, visitor); err != nil {
			t.Errorf("the pass ended early: %v", err)
		}
	})
	if visited != 4 { // the directory and its files
		t.Errorf("visited %d entries, want 4", visited)
	}
}
