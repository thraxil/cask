package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"mime/multipart"
	"net"
	"net/http"
	"time"
)

// the node is fine, but it doesn't have the file
var errNotFound = errors.New("404, probably")

// Limits on how long to wait for another node. Gossip removes nodes that are
// down within seconds, but not ones that are up and too slow to be useful.
var (
	downloadStallTimeout = 10 * time.Second
	uploadBaseTimeout    = 30 * time.Second
)

// uploadTimeout allows an extra second per megabyte
func uploadTimeout(size int) time.Duration {
	return uploadBaseTimeout + time.Duration(size)*time.Microsecond
}

// nodeTransport is the default one, except that it gives up sooner on nodes
// that don't accept connections
var nodeTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return t
}()

type node struct {
	UUID       string    `json:"uuid"`
	BaseURL    string    `json:"base_url"`
	Writeable  bool      `json:"writeable"`
	LastSeen   time.Time `json:"last_seen"`
	LastFailed time.Time `json:"last_failed"`

	// configured to be read-only, however much free space there is
	readOnly bool
}

func newNode(uuid, baseURL string, writeable bool) *node {
	return &node{
		UUID:      uuid,
		BaseURL:   baseURL,
		Writeable: writeable,
		readOnly:  !writeable,
	}
}

func (n node) LastSeenFormatted() string {
	return n.LastSeen.Format("2006-01-02 15:04:05")
}

func (n node) LastFailedFormatted() string {
	return n.LastFailed.Format("2006-01-02 15:04:05")
}

func (n node) AddFileURL() string {
	return n.BaseURL + "/local/"
}

func (n *node) AddFile(key key, f io.Reader, secret string) bool {
	resp, err := postFile(f, n.AddFileURL(), secret)
	if err != nil {
		n.recordFailure("write")
		log.Println("postFile returned false")
		log.Println(err)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		n.recordFailure("write")
		log.Println("didn't get a 200")
		log.Println(resp.StatusCode)
		return false
	}

	b, _ := io.ReadAll(resp.Body)
	// make sure it saved it as the same key
	if string(b) != key.String() {
		n.recordFailure("write")
		return false
	}
	return true
}

func (n *node) recordFailure(operation string) {
	nodeFailures.WithLabelValues(n.UUID, operation).Inc()
}

// recordReadResponse counts unexpected statuses as failures. A 404 just means
// that the node is fine but doesn't have the file.
func (n *node) recordReadResponse(operation string, resp *http.Response) {
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotFound {
		n.recordFailure(operation)
	}
}

func (n node) Unhealthy() bool {
	return n.LastFailed.After(n.LastSeen)
}

func postFile(f io.Reader, targetURL, secret string) (*http.Response, error) {
	bodyBuf := bytes.NewBufferString("")
	bodyWriter := multipart.NewWriter(bodyBuf)
	fileWriter, err := bodyWriter.CreateFormFile("file", "file.dat")
	if err != nil {
		panic(err.Error())
	}
	_, err = io.Copy(fileWriter, f)
	if err != nil {
		return nil, err
	}
	// .Close() finishes setting it up
	// do not defer this or it will make and empty POST request
	bodyWriter.Close()
	contentType := bodyWriter.FormDataContentType()
	c := http.Client{Transport: nodeTransport, Timeout: uploadTimeout(bodyBuf.Len())}
	req, err := http.NewRequest("POST", targetURL, bodyBuf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Cask-Cluster-Secret", secret)

	return c.Do(req)
}

func (n node) HashKeys() []string {
	keys := make([]string, replicas)
	h := sha1.New()
	for i := range keys {
		h.Reset()
		_, _ = io.WriteString(h, fmt.Sprintf("%s%d", n.UUID, i))
		keys[i] = fmt.Sprintf("%x", h.Sum(nil))
	}
	return keys
}

func (n node) retrieveURL(key key) string {
	return n.BaseURL + "/local/" + key.String() + "/"
}

func (n *node) Retrieve(key key, secret string) ([]byte, error) {
	// give up if the node stops sending for too long, however long the whole
	// file takes
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stalled := time.AfterFunc(downloadStallTimeout, cancel)
	defer stalled.Stop()

	c := http.Client{Transport: nodeTransport}
	req, err := http.NewRequestWithContext(ctx, "GET", n.retrieveURL(key), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Cask-Cluster-Secret", secret)
	resp, err := c.Do(req)

	if err != nil {
		n.recordFailure("retrieve")
		return nil, err
	}
	defer resp.Body.Close()
	n.recordReadResponse("retrieve", resp)
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status: %s", resp.Status)
	}
	b, err := io.ReadAll(progressReader{resp.Body, func() { stalled.Reset(downloadStallTimeout) }})
	if err != nil {
		n.recordFailure("retrieve")
		return nil, err
	}
	return b, nil
}

// progressReader calls progress after each successful read
type progressReader struct {
	r        io.Reader
	progress func()
}

func (p progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if err == nil {
		p.progress()
	}
	return n, err
}

func (n node) retrieveInfoURL(key key) string {
	return n.BaseURL + "/local/" + key.String() + "/"
}

type pingResponse struct {
	Resp *http.Response
	Err  error
}

// How long to wait for a node to say whether it has a file. Rebalancing treats
// no answer as not having it and sends the whole file, so this has to allow for
// nodes with busy disks.
const checkTimeout = 5 * time.Second

func timedHeadRequest(url string, duration time.Duration, secret string) (resp *http.Response, err error) {
	rc := make(chan pingResponse, 1)
	go func() {
		c := http.Client{}
		req, err := http.NewRequest("HEAD", url, nil)
		if err != nil {
			rc <- pingResponse{nil, err}
			return
		}
		req.Header.Set("X-Cask-Cluster-Secret", secret)
		resp, err := c.Do(req)
		rc <- pingResponse{resp, err}
	}()
	select {
	case pr := <-rc:
		resp = pr.Resp
		err = pr.Err
	case <-time.After(duration):
		err = errors.New("HEAD request timed out")
	}
	return
}

func (n *node) RetrieveInfo(key key, secret string) (bool, error) {
	url := n.retrieveInfoURL(key)
	resp, err := timedHeadRequest(url, checkTimeout, secret)
	if err != nil {
		// TODO: n.LastFailed = time.Now()
		n.recordFailure("check")
		return false, err
	}
	n.recordReadResponse("check", resp)

	// otherwise, we got the info
	// TODO: n.LastSeen = time.Now()
	return n.processRetrieveInfoResponse(resp)
}

func (n *node) processRetrieveInfoResponse(resp *http.Response) (bool, error) {
	if resp == nil {
		return false, errors.New("nil response")
	}
	defer resp.Body.Close()
	if resp.Status != "200 OK" {
		return false, errors.New("404, probably")
	}
	_, _ = io.ReadAll(resp.Body)
	return true, nil
}

type nodeHeartbeat struct {
	UUID      string `json:"uuid"`
	BaseURL   string `json:"base_url"`
	Writeable bool   `json:"writeable"`
}

// get file with specified key from the node
// return (found, file content, error)
func (n node) CheckFile(key key, secret string) (bool, []byte, error) {
	f, err := n.Retrieve(key, secret)
	if err != nil {
		// node doesn't have it
		return false, nil, nil
	}
	if !doublecheckReplica(f, key) {
		// that node had a bad copy as well
		return true, nil, errors.New("corrupt")
	}
	return true, f, nil
}

func doublecheckReplica(f []byte, key key) bool {
	hn := sha1.New()
	_, _ = hn.Write(f)
	nhash := fmt.Sprintf("%x", hn.Sum(nil))
	return "sha1:"+nhash == key.String()
}

func (n *node) updateFreeSpaceStatus(minFreeSpace uint64, backend backend) {
	if backend.LimitedSpace() {
		freeSpace := backend.FreeSpace()
		diskFreeSpace.Set(float64(freeSpace))
		diskMinFreeSpace.Set(float64(minFreeSpace))
		if n.Writeable {
			if freeSpace < minFreeSpace {
				n.Writeable = false
			}
		} else {
			if freeSpace > minFreeSpace && !n.readOnly {
				n.Writeable = true
			}
		}
	}
	if n.Writeable {
		nodeWriteable.Set(1)
	} else {
		nodeWriteable.Set(0)
	}
}

func (n *node) WatchFreeSpace(minFreeSpace uint64, backend backend) {
	for {
		n.updateFreeSpaceStatus(minFreeSpace, backend)
		baseTime := 300
		jitter := rand.Intn(5)
		time.Sleep(time.Duration((baseTime*3)+jitter) * time.Second)
	}
}
