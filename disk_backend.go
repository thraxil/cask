package main

import (
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/thraxil/randwalk"
)

type diskBackend struct {
	Root string
}

func newDiskBackend(root string) *diskBackend {
	return &diskBackend{Root: root}
}

func (d diskBackend) String() string {
	return "Disk"
}

func (d *diskBackend) Write(key key, r io.ReadCloser) error {
	path := d.Root + key.Algorithm + "/" + key.AsPath()
	log.Printf("writing to %s\n", path)
	f, err := createDataFile(path)
	if err != nil {
		log.Println("couldn't create file")
		log.Println(err)
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, r)
	if err != nil {
		log.Println("error copying data into file")
		log.Println(err)
		return err
	}
	return nil
}

// createDataFile makes the directory for a key and opens the data file in it. A
// Delete of a nearby key can remove the new directories while they're still
// empty, so this tries again if they disappear.
func createDataFile(path string) (f *os.File, err error) {
	for range 100 {
		err = os.MkdirAll(path, 0755)
		if err == nil {
			f, err = os.OpenFile(path+"/data", os.O_CREATE|os.O_RDWR, 0644)
		}
		// MkdirAll can also fail with "exists", if a directory that
		// another Write made is deleted while MkdirAll is checking it
		if !os.IsNotExist(err) && !os.IsExist(err) {
			break
		}
	}
	return f, err
}

func (d diskBackend) Read(key key) ([]byte, error) {
	path := d.Root + key.Algorithm + "/" + key.AsPath() + "/data"
	return os.ReadFile(path)
}

func (d diskBackend) Exists(key key) bool {
	path := d.Root + key.Algorithm + "/" + key.AsPath() + "/data"
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return false
	}
	return true
}

func (d diskBackend) Delete(key key) error {
	path := d.Root + key.Algorithm + "/" + key.AsPath()
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	// Remove the parent directories that are now empty too. Otherwise they
	// pile up, and AAE has to read them all. os.Remove fails on a directory
	// that isn't empty, so this can't remove other files.
	for range strings.Count(key.AsPath(), "/") {
		path = filepath.Dir(path)
		if os.Remove(path) != nil {
			break
		}
	}
	return nil
}

// the only File methods that we care about
// makes it easier to mock
type fileish interface {
	IsDir() bool
	Name() string
}

// part of the path that's not a directory or extension
func basename(path string) string {
	filename := filepath.Base(path)
	ext := filepath.Ext(filename)
	return filename[:len(filename)-len(ext)]
}

func visitPreChecks(path string, f fileish, err error, c *cluster) (bool, error) {
	if os.IsNotExist(err) {
		// deleted since its parent directory was read
		return true, nil
	}
	if err != nil {
		log.Printf("visit was handed an error: %s", err.Error())
		return true, err
	}
	if c == nil {
		log.Println("verifier.visit was given a nil cluster")
		return true, errors.New("nil cluster")
	}

	if f.IsDir() {
		return true, nil
	}
	if basename(path) != "data" {
		return true, nil
	}
	return false, nil
}

type diskVerifier struct {
	b   diskBackend
	c   *cluster
	chF chan func()
}

func (d diskBackend) NewVerifier(c *cluster) verifier {
	v := &diskVerifier{
		b:   d,
		c:   c,
		chF: make(chan func()),
	}
	go v.run()
	return v
}

func (v *diskVerifier) run() {
	for f := range v.chF {
		f()
	}
}

func (v *diskVerifier) Verify(path string, key key, h string) error {
	r := make(chan error)
	go func() {
		v.chF <- func() {
			r <- v.doVerify(path, key, h)
		}
	}()
	return <-r
}

// does the same thing as Verify(), but given only the key
// so it is expected to get the path, compute the hash of the
// file and then do the verify.
func (v *diskVerifier) VerifyKey(key key) error {
	r := make(chan error)
	go func() {
		v.chF <- func() {
			path := v.b.Root + key.Algorithm + "/" + key.AsPath() + "/data"
			h := sha1.New()
			file, err := os.Open(path)
			if err != nil {
				log.Printf("error opening %s\n", path)
				r <- err
				return
			}
			defer file.Close()
			_, err = io.Copy(h, file)
			if err != nil {
				log.Printf("error copying %s\n", path)
				r <- err
				return
			}
			hash := fmt.Sprintf("%x", h.Sum(nil))
			r <- v.doVerify(path, key, hash)
		}
	}()
	return <-r
}

func (v *diskVerifier) doVerify(path string, key key, h string) error {
	if key.String() == "sha1:"+h {
		verifications.WithLabelValues("ok").Inc()
		return nil
	}
	log.Printf("corrupted file %s\n", path)
	repaired, err := v.repairFile(path, key)
	if err != nil {
		verifications.WithLabelValues("failed").Inc()
		log.Printf("error trying to repair file")
		return err
	}
	if repaired {
		verifications.WithLabelValues("repaired").Inc()
		log.Printf("successfully repaired file")
		return nil
	}
	verifications.WithLabelValues("failed").Inc()
	return errors.New("unrepairable file")
}

func (v *diskVerifier) repairFile(path string, key key) (bool, error) {
	nodesToCheck := v.c.ReadOrder(key.String())
	for _, n := range nodesToCheck {
		if n.UUID == v.c.Myself.UUID {
			continue
		}
		found, f, err := n.CheckFile(key, v.c.secret)
		if found && err == nil {
			err := v.replaceFile(path, f)
			if err != nil {
				log.Println("error replacing the file")
				continue
			}
			return true, nil
		}

	}

	return false, errors.New("no good copies found")
}

func (v *diskVerifier) replaceFile(path string, file []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		log.Println("couldn't open for writing")
		f.Close()
		return err
	}
	_, err = f.Write(file)
	f.Close()
	if err != nil {
		log.Println("couldn't write file")
		return err
	}
	return nil
}

func visit(path string, f os.FileInfo, err error, c *cluster, s site) error {
	defer func() {
		if r := recover(); r != nil {
			aaeFailures.Inc()
			log.Printf("Error in active anti-entropy.visit() [%s] %s\n", c.Myself.UUID, path)
			log.Println(r)
		}
	}()

	done, err := visitPreChecks(path, f, err, c)
	if done {
		return err
	}

	defer func() {
		jitter := rand.Intn(5)
		time.Sleep(time.Duration(s.AAEInterval+jitter) * time.Second)
	}()

	log.Printf("AAE visiting %s\n", path)
	aaeFilesChecked.Inc()

	key, err := keyFromPath(path)
	if err != nil {
		log.Println("couldn't get key from path")
		return nil
	}
	h := sha1.New()
	file, err := os.Open(path)
	if err != nil {
		log.Printf("error opening %s\n", path)
		return err
	}
	defer file.Close()
	_, err = io.Copy(h, file)
	if err != nil {
		log.Printf("error copying %s\n", path)
		return err
	}
	hash := fmt.Sprintf("%x", h.Sum(nil))
	err = s.Verify(path, *key, hash)
	if err != nil {
		return err
	}

	err = s.Rebalance(*key)
	if err != nil {
		return err
	}

	return nil
}

func makeVisitor(fn func(string, os.FileInfo, error, *cluster, site) error,
	c *cluster, s site) func(path string, f os.FileInfo, err error) error {
	return func(path string, f os.FileInfo, err error) error {
		err = fn(path, f, err, c, s)
		if err != nil {
			aaeFailures.Inc()
			log.Printf("AAE failed on %s: %v\n", path, err)
		}
		// returning the error would end the pass, and one bad file
		// shouldn't keep the rest from being checked
		return nil
	}
}

func (d diskBackend) ActiveAntiEntropy(cluster *cluster, site site, interval int) {
	for {
		_, err := os.ReadDir(d.Root)
		if err != nil {
			fmt.Printf("Can't get a directory listing for %s. Let's fail fast.\n", d.Root)
			os.Exit(1)
		}
		jitter := rand.Intn(5)
		time.Sleep(time.Duration(interval+jitter) * time.Second)
		log.Println("AAE starting at the top")
		err = d.aaePass(cluster, site)
		if err != nil {
			log.Printf("randwalk.Walk() returned %v\n", err)
		}
	}
}

// aaePass visits every file once, in random order.
func (d diskBackend) aaePass(cluster *cluster, site site) error {
	start := time.Now()
	err := randwalk.Walk(d.Root, makeVisitor(visit, cluster, site))
	if err == nil {
		recordAAEPass(start)
	}
	return err
}

func (d diskBackend) LimitedSpace() bool {
	return true
}

func (d diskBackend) FreeSpace() uint64 {
	var stat syscall.Statfs_t
	_ = syscall.Statfs(d.Root, &stat)
	return stat.Bavail * uint64(stat.Bsize)
}
