package main

import (
	"encoding/json"
	"errors"
	"log"
	"mime/multipart"
	"sort"
	"strconv"
	"time"

	"github.com/hashicorp/memberlist"
)

const replicas = 16

type cluster struct {
	Myself            *node
	secret            string
	neighbors         map[string]node
	chF               chan func()
	HeartbeatInterval int
}

func newCluster(myself *node, secret string, heartbeatInterval int) *cluster {
	if heartbeatInterval < 1 {
		// unset. default to 1 minute
		heartbeatInterval = 60
	}

	c := &cluster{
		Myself:            myself,
		secret:            secret,
		neighbors:         make(map[string]node),
		chF:               make(chan func()),
		HeartbeatInterval: heartbeatInterval,
	}
	go c.backend()

	return c
}

func (c *cluster) jsonSerialize() []byte {
	var hb = heartbeat{
		UUID:      c.Myself.UUID,
		BaseURL:   c.Myself.BaseURL,
		Writeable: c.Myself.Writeable,
		Secret:    c.secret,
	}
	b, _ := json.Marshal(hb)
	return b
}

// implement memberlist.Delegate interface
func (c *cluster) GetBroadcasts(overhead, limit int) [][]byte {
	// we have no messages of our own to send
	return nil
}

func (c *cluster) NodeMeta(limit int) []byte {
	return c.jsonSerialize()
}

func (c *cluster) NotifyMsg([]byte) {
}

func (c *cluster) LocalState(join bool) []byte {
	return c.jsonSerialize()
}

func (c *cluster) MergeRemoteState(buf []byte, join bool) {
	var hb heartbeat
	if err := json.Unmarshal(buf, &hb); err != nil {
		return
	}
	n := node{
		UUID: hb.UUID, BaseURL: hb.BaseURL, Writeable: hb.Writeable,
		LastSeen: time.Now()}
	if c.CheckSecret(hb.Secret) {
		c.UpdateNeighbor(n)
	}
}

// implement memberlist.EventDelegate interface
func (c *cluster) NotifyJoin(joinNode *memberlist.Node) {
	var hb heartbeat
	if err := json.Unmarshal(joinNode.Meta, &hb); err != nil {
		return
	}
	n := node{
		UUID: hb.UUID, BaseURL: hb.BaseURL, Writeable: hb.Writeable,
		LastSeen: time.Now()}
	if c.CheckSecret(hb.Secret) {
		c.AddNeighbor(n)
		clusterJoins.Inc()
	}
}

func (c *cluster) NotifyLeave(leaveNode *memberlist.Node) {
	var hb heartbeat
	if err := json.Unmarshal(leaveNode.Meta, &hb); err != nil {
		return
	}
	n := node{
		UUID: hb.UUID, BaseURL: hb.BaseURL, Writeable: hb.Writeable,
		LastSeen: time.Now()}
	if c.CheckSecret(hb.Secret) {
		c.RemoveNeighbor(n)
		clusterLeaves.Inc()
	}
}

func (c *cluster) NotifyUpdate(updateNode *memberlist.Node) {
	var hb heartbeat
	if err := json.Unmarshal(updateNode.Meta, &hb); err != nil {
		return
	}
	n := node{
		UUID: hb.UUID, BaseURL: hb.BaseURL, Writeable: hb.Writeable,
		LastSeen: time.Now()}
	if c.CheckSecret(hb.Secret) {
		c.UpdateNeighbor(n)
	}
}

// serialize all reads/writes through here
func (c *cluster) backend() {
	for f := range c.chF {
		f()
	}
}

func (c *cluster) AddNeighbor(n node) {
	c.chF <- func() {
		c.neighbors[n.UUID] = n
		clusterTotal.Set(float64(len(c.neighbors)))
	}
}

func (c *cluster) RemoveNeighbor(n node) {
	c.chF <- func() {
		delete(c.neighbors, n.UUID)
		clusterTotal.Set(float64(len(c.neighbors)))
	}
}

type gnresp struct {
	N []node
}

func (c *cluster) GetNeighbors() []node {
	r := make(chan gnresp)
	go func() {
		c.chF <- func() {
			neighbs := make([]node, len(c.neighbors))
			var i = 0
			for _, value := range c.neighbors {
				neighbs[i] = value
				i++
			}
			r <- gnresp{neighbs}
		}
	}()
	resp := <-r
	return resp.N
}

type fResp struct {
	N   *node
	Err bool
}

func (c cluster) FindNeighborByUUID(uuid string) (*node, bool) {
	r := make(chan fResp)
	go func() {
		c.chF <- func() {
			n, ok := c.neighbors[uuid]
			r <- fResp{&n, ok}
		}
	}()
	resp := <-r
	return resp.N, resp.Err
}

func (c *cluster) UpdateNeighbor(neighbor node) {
	c.chF <- func() {
		if n, ok := c.neighbors[neighbor.UUID]; ok {
			n.BaseURL = neighbor.BaseURL
			n.Writeable = neighbor.Writeable
			if neighbor.LastSeen.Sub(n.LastSeen) > 0 {
				n.LastSeen = neighbor.LastSeen
			}
			c.neighbors[neighbor.UUID] = n
		}
	}
}

func (c *cluster) FailedNeighbor(neighbor node) {
	c.chF <- func() {
		if n, ok := c.neighbors[neighbor.UUID]; ok {
			n.Writeable = false
			n.LastFailed = time.Now()
			c.neighbors[neighbor.UUID] = n
		}
	}
}

// ReadFailed notes that a node couldn't be read from. Unlike FailedNeighbor, it
// doesn't stop writes to it.
func (c *cluster) ReadFailed(neighbor node) {
	c.chF <- func() {
		if n, ok := c.neighbors[neighbor.UUID]; ok {
			n.LastFailed = time.Now()
			c.neighbors[neighbor.UUID] = n
		}
	}
}

type listResp struct {
	Ns []node
}

func (c cluster) NeighborsInclusive() []node {
	r := make(chan listResp)
	go func() {
		c.chF <- func() {
			a := make([]node, 1)
			a[0] = *c.Myself

			neighbs := make([]node, len(c.neighbors))
			var i = 0
			for _, value := range c.neighbors {
				neighbs[i] = value
				i++
			}

			a = append(a, neighbs...)
			r <- listResp{a}
		}
	}()
	resp := <-r
	return resp.Ns
}

func (c cluster) WriteableNeighbors() []node {
	var all = c.NeighborsInclusive()
	var p []node // == nil
	for _, i := range all {
		if i.Writeable {
			p = append(p, i)
		}
	}
	return p
}

type ringEntry struct {
	Node node
	Hash string
}

type ringEntryList []ringEntry

func (p ringEntryList) Swap(i, j int)      { p[i], p[j] = p[j], p[i] }
func (p ringEntryList) Len() int           { return len(p) }
func (p ringEntryList) Less(i, j int) bool { return p[i].Hash < p[j].Hash }

func (c cluster) Ring() ringEntryList {
	// TODO: cache the ring so we don't have to regenerate
	// every time. it only changes when a node joins or leaves
	return neighborsToRing(c.NeighborsInclusive())
}

func (c cluster) WriteRing() ringEntryList {
	return neighborsToRing(c.WriteableNeighbors())
}

func neighborsToRing(neighbors []node) ringEntryList {
	keys := make(ringEntryList, replicas*len(neighbors))
	for i := range neighbors {
		node := neighbors[i]
		nkeys := node.HashKeys()
		for j := range nkeys {
			keys[i*replicas+j] = ringEntry{Node: node, Hash: nkeys[j]}
		}
	}
	sort.Sort(keys)
	return keys
}

// returns the list of all nodes in the order
// that the given hash will choose to write to them
func (c cluster) WriteOrder(hash string) []node {
	return hashOrder(hash, len(c.GetNeighbors())+1, c.WriteRing())
}

// returns the list of all nodes in the order
// that the given hash will choose to try to read from them
func (c cluster) ReadOrder(hash string) []node {
	return hashOrder(hash, len(c.GetNeighbors())+1, c.Ring())
}

func hashOrder(hash string, size int, ring []ringEntry) []node {
	// our approach is to find the first bucket after our hash,
	// partition the ring on that and put the first part on the
	// end. Then go through and extract the ordering.

	// so, with a ring of [1,2,3,4,5,6,7,8,9,10]
	// and a hash of 7, we partition it into
	// [1,2,3,4,5,6] and [7,8,9,10]
	// then recombine them into
	// [7,8,9,10] + [1,2,3,4,5,6]
	// [7,8,9,10,1,2,3,4,5,6]
	var partitionIndex = 0
	for i, r := range ring {
		// TODO: how will we support other hash types?
		if "sha1:"+r.Hash > hash {
			partitionIndex = i
			break
		}
	}
	// yay, slices
	reordered := append(ring[partitionIndex:], ring[:partitionIndex]...)

	results := make([]node, size)
	var seen = map[string]bool{}
	var i = 0
	for _, r := range reordered {
		if !seen[r.Node.UUID] {
			results[i] = r.Node
			i++
			seen[r.Node.UUID] = true
		}
	}
	// there may be fewer distinct nodes than size. leave off the blanks
	return results[:i]
}

// how long to try a node last after it fails
const failedNodeDelay = 30 * time.Second

// failedLast moves nodes that failed recently to the end. They still have to be
// tried, since one of them could have the only copy. This is only for choosing
// where to read from: rebalancing uses ReadOrder to decide where files belong,
// which shouldn't change because of a failure.
func failedLast(nodes []node) []node {
	var ok, failed []node
	for _, n := range nodes {
		if time.Since(n.LastFailed) < failedNodeDelay {
			failed = append(failed, n)
		} else {
			ok = append(ok, n)
		}
	}
	return append(ok, failed...)
}

func (c *cluster) Retrieve(key key) ([]byte, error) {
	// we don't have the full-size, so check the cluster
	nodesToCheck := failedLast(c.ReadOrder(key.String()))
	// this is where we go down the list and ask the other
	// nodes for the image
	// TODO: parallelize this
	for _, n := range nodesToCheck {
		if n.UUID == c.Myself.UUID {
			// checking ourself would be silly
			continue
		}
		log.Printf("ask node %s for it\n", n.UUID)
		f, err := n.Retrieve(key, c.secret)
		if err == nil {
			// got it, return it
			log.Println("   they had it")
			return f, nil
		}
		if errors.Is(err, errNotFound) {
			log.Println("   they didn't have it. try another")
		} else {
			log.Printf("   request failed: %v. try another\n", err)
			c.ReadFailed(n)
		}
	}
	return nil, errors.New("not found in the cluster")
}

func (c *cluster) AddFile(key key, f multipart.File, replication int, minReplication int) bool {
	nodes := c.WriteOrder(key.String())
	var saveCount = 0
	for _, n := range nodes {
		if n.BaseURL == "" {
			continue
		}
		if n.Writeable {
			if n.AddFile(key, f, c.secret) {
				saveCount++
				n.LastSeen = time.Now()
				c.UpdateNeighbor(n)
			} else {
				c.FailedNeighbor(n)
			}
			_, _ = f.Seek(0, 0)
			if saveCount >= replication {
				break
			}
		}
	}
	uploads.WithLabelValues(strconv.Itoa(saveCount)).Inc()
	return saveCount >= minReplication
}

type heartbeat struct {
	UUID      string `json:"uuid"`
	BaseURL   string `json:"base_url"`
	Writeable bool   `json:"writeable"`
	Secret    string `json:"secret"`

	Neighbors []nodeHeartbeat `json:"neighbors"`
}

func (c cluster) CheckSecret(s string) bool {
	return c.secret == s
}
