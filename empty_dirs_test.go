package main

import (
	"bytes"
	"io"
	"os"
	"sync"
	"testing"
)

func writeKey(t *testing.T, b *diskBackend, s string) *key {
	t.Helper()
	k, err := keyFromString(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Write(*k, io.NopCloser(bytes.NewBufferString("data"))); err != nil {
		t.Fatalf("writing %s: %v", s, err)
	}
	return k
}

func Test_Delete_RemovesEmptyParents(t *testing.T) {
	b := newDiskBackend(t.TempDir() + "/")
	k1 := writeKey(t, b, "sha1:aabb000000000000000000000000000000000001")
	k2 := writeKey(t, b, "sha1:aacc000000000000000000000000000000000002")

	if err := b.Delete(*k1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.Root + "sha1/aa/bb"); !os.IsNotExist(err) {
		t.Errorf("sha1/aa/bb should be gone: %v", err)
	}
	if !b.Exists(*k2) {
		t.Error("deleting one key removed another")
	}

	if err := b.Delete(*k2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.Root + "sha1/aa"); !os.IsNotExist(err) {
		t.Errorf("sha1/aa should be gone: %v", err)
	}
	if _, err := os.Stat(b.Root + "sha1"); err != nil {
		t.Errorf("sha1 itself should stay: %v", err)
	}
	// deleting a key that isn't there is still fine
	if err := b.Delete(*k2); err != nil {
		t.Errorf("deleting a missing key: %v", err)
	}
}

// Delete can remove the directories that Write has just made
func Test_Write_DuringDeletes(t *testing.T) {
	b := newDiskBackend(t.TempDir() + "/")
	var wg sync.WaitGroup
	// these share all but the last directory
	for _, s := range []string{
		"sha1:aabb000000000000000000000000000000000001",
		"sha1:aabb000000000000000000000000000000000002",
		"sha1:aabb000000000000000000000000000000000003",
	} {
		k, _ := keyFromString(s)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 1000 {
				if err := b.Write(*k, io.NopCloser(bytes.NewBufferString("data"))); err != nil {
					t.Errorf("Write: %v", err)
					return
				}
				if got, err := b.Read(*k); err != nil || string(got) != "data" {
					t.Errorf("Read: %q, %v", got, err)
					return
				}
				if err := b.Delete(*k); err != nil {
					t.Errorf("Delete: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func Test_visitPreChecks_VanishedDirectory(t *testing.T) {
	c := newCluster(newNode("self", "http://localhost:1", true), "secret", 60)
	_, err := os.Lstat(t.TempDir() + "/gone")
	if done, err := visitPreChecks("gone", nil, err, c); !done || err != nil {
		t.Errorf("got %v, %v, want true, nil", done, err)
	}
	if done, err := visitPreChecks("denied", nil, os.ErrPermission, c); !done || err == nil {
		t.Errorf("other errors should still be reported, got %v, %v", done, err)
	}
}
