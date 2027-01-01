[![Build Status](https://travis-ci.org/thraxil/cask.svg?branch=master)](https://travis-ci.org/thraxil/cask)
[![Coverage Status](https://coveralls.io/repos/github/thraxil/cask/badge.svg?branch=master)](https://coveralls.io/github/thraxil/cask?branch=master)
[![Go Report Card](https://goreportcard.com/badge/github.com/thraxil/cask)](https://goreportcard.com/report/github.com/thraxil/cask)

Cask is a simple content-addressed storage cluster with
a REST interface. Suitable as a building block for building
a more useful system on top of (eg, see
[Reticulum](http://thraxil.github.io/reticulum/) or [hakmes](https://github.com/thraxil/hakmes))

The simple public interface for any node in the cluster is:

    POST / --> post a file to the cluster. returns Key
    GET / -> show basic info about the node/cluster
    GET /file/<Key>/ -> retrieve a file based on the Key
    GET /status/ -> show node/cluster status (JSON)

By default (for now), keys are SHA1 hashes of the files.

Additionally, nodes in the cluster communicate with each other over
HTTP.

    POST /local/ --> post a file to this node. returns Key
    GET /local/<Key>/ -> retrieve a file from this node by Key
    HEAD /local/<Key>/ -> find out if the node has this Key locally
    POST /join/ -> add a node to the cluster
    POST /heartbeat/ -> tell the node that I (another node) am alive
                        and well.

Features:

* Uploaded files are replicated across the cluster, placed to N nodes via a
  distributed hashtable.
* Nodes learn about cluster status via a Gossip protocol.
* An active anti-entropy process runs on each node, checking
  integrity and replication of stored files and balancing across the
  cluster.
* Read-repair. When you download a file from a node, it verifies the
  local copy and makes sure it is correctly balanced on the cluster.
* Pluggable Storage backends. Currently local disk and S3
  are implemented, with plans for Google Drive, etc.

What Cask doesn't do:

* Cask stores no metadata whatsoever. Not even a mimetype. Data
  uploaded is just a binary blob that is returned as
  `application/octet`
* Cask cannot delete files. Once it's uploaded to a node, it's up.
* No security. Your cask server should be treated as an internal
  service and not be publically exposed.

These limitations are because Cask is meant to be a component in a
larger system.


Metrics
=======

Each node serves [Prometheus](https://prometheus.io/) metrics about itself
at `/metrics`. Besides the standard Go runtime and process metrics:

* `cask_http_request_duration_seconds`: histogram of request times by
  `route`, `method`, and `code`. Its `_count` series is the number of requests.
* `cask_file_lookups_total`: `GET /file/<Key>/` requests by `result`: `local`
  (this node had it), `cluster` (fetched from another node), or `miss`.
  Requests answered with a 304 are not counted.
* `cask_node_failures_total`: failed requests to other nodes by `node` (UUID)
  and `operation` (`retrieve`, `check`, or `write`). A node not having a
  file is not a failure.
* `cask_verify_total`: integrity checks of local files by `result`: `ok`,
  `repaired`, or `failed`.
* `cask_aae_files_checked_total` and `cask_aae_failures_total`: active
  anti-entropy progress and errors.
* `cask_aae_last_completed_timestamp_seconds` and
  `cask_aae_last_pass_duration_seconds`: when active anti-entropy last
  finished a full pass, and how long that took. Both are 0 until the first
  full pass after startup. On the disk backend, an error ends a pass early,
  and it doesn't count as completed. On S3, a pass covers at most 1000 keys.
* `cask_uploads_total`: files uploaded through this node by the number of
  `copies` saved. An upload succeeds if at least one copy is saved, so watch
  this for uploads that are under-replicated.
* `cask_rebalance_*_total`: rebalancing activity. `cask_rebalance_copies_total`
  counts the copies written to other nodes.
* `cask_node_writeable`, `cask_disk_free_bytes`, and
  `cask_disk_min_free_bytes`: whether the node accepts writes, its free disk
  space, and the level below which it becomes read-only. These are updated
  about every 15 minutes. The disk space metrics stay at 0 with the S3 backend.
* `cask_cluster_*`: cluster membership.

Some useful queries:

    # requests per second
    sum by (instance) (rate(cask_http_request_duration_seconds_count[5m]))

    # 95th percentile request time for each route
    histogram_quantile(0.95, sum by (le, route) (rate(cask_http_request_duration_seconds_bucket[5m])))

    # local hit ratio
    sum(rate(cask_file_lookups_total{result="local"}[5m])) / sum(rate(cask_file_lookups_total[5m]))

    # uploads in the last hour that got fewer than 3 copies (for CASK_REPLICATION=3)
    sum(increase(cask_uploads_total{copies=~"0|1|2"}[1h]))

    # nodes that are within 10% of becoming read-only
    cask_disk_free_bytes < 1.1 * cask_disk_min_free_bytes


Deploying
=========

CI publishes a release for each commit to `main` that passes the tests.
`make deploy` deploys the latest one to thunk through the ansible cask role
in `~/code/sys/ansible/home` (`ANSIBLE_DIR`), running only that role. It
updates the pinned version there and restarts the nodes one at a time.
`make deploy VERSION=r3` deploys a particular release, for example to roll
back.


Configuration
=============

12-factor style, each cask node is configured through environment
variables, all starting with `CASK_`. See the `env*` files in the test
directory for examples of a simple cluster's settings. The ones that it expects:

CASK_PORT
---------

Port to listen on.

CASK_GOSSIP_PORT
----------------

Port for gossip protocol (can work with only TCP access, but allowing
UDP access to this port will also speed things up).

CASK_BASE_URL
-------------

Public base url. Leave off the trailing slash. eg,
`http://localhost:8080`

CASK_UUID
---------

Unique ID for the node. Every node in the cluster MUST have a unique
ID. This doesn't strictly have to be a UUID, but it's recommended. An
easy way to generate a unique id for each node is with

    python -c "import uuid; print uuid.uuid4()"

Try not to change these during the life of the cluster. The UUID is
also the key used to determine which segments of the ring that node
claims. So if you change the UUID after files have been written to it,
many of them will likely have to move.

CASK_WRITEABLE
--------------

Is this node writeable? Defaults to true. If you set it to false, the
node is read-only: it still serves files, but it won't accept any new
ones. Files already on the node stay there.

A writeable node also becomes read-only by itself while its free disk
space is below `CASK_KEEP_FREE` (in bytes, defaults to 10GB). This doesn't
apply to the S3 backend.

CASK_BACKEND
------------

What is the storage backend for the node. Currently only 'disk' is implemented.

CASK_DISK_BACKEND_ROOT
----------------------

Root directory for the disk storage backend. Full path is
recommended. Obviously the user that the node is running as must have
read and write permissions to it.

CASK_NEIGHBORS
--------------

A comma seperated list of other nodes. If this exists, the cask node
will try, upon startup, to join those other nodes. This is handy for
bootstrapping the cluster.

CASK_REPLICATION
----------------

How many nodes to attempt to replicate to. Defaults to 1. You will want
to have at least this many (writeable) nodes in your cluster. An upload
succeeds as long as at least one copy is saved. If there are fewer copies
than this, active anti-entropy makes the rest when it gets to the file.

CASK_MAX_REPLICATION
--------------------

As nodes come and go, sometimes you get extra copies of files on nodes
that aren't at the front of the list for a given key. The active
anti-entropy system will clear them out from the excess nodes if there
are more than this many copies. Must be higher than
`CASK_REPLICATON`, but you probably don't want it *much* higher.

CASK_CLUSTER_SECRET
-------------------

Shared secret key for the cluster. Every node must be configured with
exactly the same value for this field.

CASK_HEARTBEAT_INTERVAL
-----------------------

How many seconds to sleep in between heartbeats. On each heartbeat, a
node wakes up and sends a heartbeat signal to all the neighbors that
it knows about to let them know it's still alive. Set this low enough
that a dead node will be detected fairly quickly, but not so low that
you waste a ton of bandwidth with heartbeats.

CASK_AAE_INTERVAL
-----------------

How many seconds to sleep in between active anti-entropy file
checks. This interval times the number of files stored on each node
will be roughly how long it takes to verify and rebalance your entire
repository. So think about how important that refresh period is and
balance it against how much CPU and bandwidth the AAE system will
consume.

CASK_MAX_PROCS
--------------

Maximum number of CPUs that can be executing simultaneously. Defaults
to the number of CPU cores on your system. Set it lower if you want to
reduce concurrency for some reason.

CASK_READ_TIMEOUT
-----------------

Max read timeout for HTTP(S) server. Defaults to 5 (seconds).

CASK_WRITE_TIMEOUT
------------------

Max write timeout for HTTP(S) server. Defaults to 20 (seconds). If you
serve really large files out of your cluster, you may need to increase
this.

CASK_SSL_CERTIFICATE and CASK_SSL_KEY
-------------------------------------

Paths to certificate and key files. If you set these, you must also
set your BASE_URL to start with 'https://'. This will cause Cask to
serve via TLS. Otherwise, you get plain HTTP.

Be careful of self-signed certificates and such. Go's TLS client
library is very picky about that sort of thing.

CASK_S3_ACCESS_KEY, CASK_S3_SECRET_KEY, and CASK_S3_BUCKET
----------------------------------------------------------

To use S3 storage, you must set the `CASK_BACKEND` to 's3' and put in
appropriate values for these.


