# nodestatus

A tool to monitor JunoCash nodes. Supports both CLI mode for quick checks and a web server mode with persistent storage, REST API, and a web dashboard.

## Features

- **CLI Mode**: Quick one-off node status checks
- **Web Server Mode**: Persistent monitoring with SQLite database
- **Web Dashboard**: Real-time node status with sortable columns
- **REST API**: Add, remove, and query nodes programmatically
- **Geo Lookup**: Shows country, ASN, and network name for each node
- **Background Checking**: Automatic periodic status checks

## Building

```bash
go build -o nodestatus .
```

Or with make:

```bash
make            # ./nodestatus for this machine
make linux      # static dist/juno-node-status-linux-amd64
make clean      # remove the binaries
make distclean  # also remove the downloaded geo data files in data/ (alias: disclean)
```

No cgo is needed (SQLite is the pure-Go `modernc.org/sqlite`), so cross-compiling is plain Go:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/juno-node-status-linux-amd64 .
```

## Installing as a service (Debian)

`-install` sets the server up as a systemd service. Run it as root on the target machine:

```bash
sudo ./nodestatus -install
```

By default it:
- creates the system group and user `jns` (no login shell, home `/var/lib/juno-node-status`)
- creates `/var/lib/juno-node-status` (working directory, SQLite database) and `/var/lib/juno-node-status/data` (geo data), owned by `jns:jns`
- copies the binary to `/usr/local/bin/juno-node-status`
- downloads the initial geo databases into the data directory
- writes `/etc/systemd/system/jns.service` (runs as `jns:jns`, listens on `127.0.0.1:8082`, with systemd sandboxing; before each start it runs `chown -R jns:jns /var/lib/juno-node-status` as root), then enables and starts it

Running it again is safe: an existing user and group are kept, geo files less than 2 days old are kept, and the service is restarted with the new binary.

| Option | Default | Description |
|--------|---------|-------------|
| `-user` | jns | Service user (created if missing) |
| `-group` | jns | Service group (created if missing) |
| `-service` | jns | systemd service name |
| `-listen` | 127.0.0.1:8082 | Listen address written into the service |
| `-workdir` | /var/lib/juno-node-status | Working directory; geo data goes in `<workdir>/data` |
| `-db` | `<workdir>/nodestatus.db` | SQLite database path (absolute) |
| `-bin` | /usr/local/bin/juno-node-status | Where to install the binary |
| `-no-start` | false | Enable the service but don't start it |
| `-dry-run` | false | Print every step and the unit file without changing anything |

`-interval`, `-network`, `-workers`, `-timeout` and `-geo-update-interval` are also written into the service.

```bash
sudo ./nodestatus -install -listen 0.0.0.0:8082 -service juno-status
./nodestatus -install -dry-run            # preview, works on any OS, no root needed
systemctl status jns
journalctl -u jns -f
```

Copy the Linux build (see Building) to the server and run `-install` from it.

### Uninstalling

```bash
sudo ./nodestatus -uninstall          # stop + disable the service, remove the unit file and binary
sudo ./nodestatus -uninstall -purge   # also delete /var/lib/juno-node-status and the jns user and group
./nodestatus -uninstall -purge -dry-run
```

By default the database, geo data and the `jns` user are kept, so a later `-install` picks up where it left off. `-uninstall` takes the same `-service`, `-bin`, `-workdir`, `-user` and `-group` options as `-install`; pass the same values you installed with. `-purge` refuses to delete system directories or short paths such as `/var/lib`.

## Web Server Mode

Start the web server for persistent monitoring:

```bash
./nodestatus -serve
```

### Server Options

| Option | Default | Description |
|--------|---------|-------------|
| `-serve` | false | Run as web server |
| `-listen` | 0.0.0.0:8082 | Address to listen on |
| `-db` | nodestatus.db | SQLite database path |
| `-interval` | 60 | Check interval in seconds |
| `-import` | | Import nodes from file on startup |
| `-network` | mainnet | Network: mainnet, testnet, or regtest |
| `-workers` | 10 | Number of parallel workers |
| `-timeout` | 10 | Connection timeout in seconds |
| `-geo-update-interval` | 48h | Re-download geo data when older than this (0 disables) |

### Examples

```bash
# Start server with defaults
./nodestatus -serve

# Custom port and database
./nodestatus -serve -listen :3000 -db mydata.db

# Import nodes from file on startup
./nodestatus -serve -import nodes.txt

# Faster check interval (30 seconds)
./nodestatus -serve -interval 30
```

### Web Dashboard

Open http://localhost:8082 in your browser to access the dashboard.

Features:
- Real-time node status display
- Sortable columns (click headers to sort asc/desc)
- Add/delete nodes via UI
- Manual refresh and "Check All" buttons
- Auto-refresh every 30 seconds

### REST API

#### List all nodes
```bash
curl http://localhost:8082/api/nodes
```

#### List nodes by network
```bash
curl http://localhost:8082/api/nodes?network=mainnet
```

#### Get single node
```bash
curl http://localhost:8082/api/nodes/1
```

#### Add a node
```bash
curl -X POST http://localhost:8082/api/nodes \
  -H "Content-Type: application/json" \
  -d '{"address": "192.168.1.1:8234", "network": "mainnet"}'
```

#### Delete a node
```bash
curl -X DELETE http://localhost:8082/api/nodes/1
```

#### Trigger immediate check
```bash
curl -X POST http://localhost:8082/api/check
```

### API Response Format

```json
{
  "id": 1,
  "address": "5.161.241.88:8234",
  "network": "mainnet",
  "version": 170141,
  "user_agent": "/JunoCash:0.9.7/",
  "block_height": 39510,
  "services": 5,
  "reachable": true,
  "latency_ms": 380,
  "country": "US",
  "asn": "213230",
  "net_name": "Hetzner Online GmbH",
  "last_checked": "2025-12-11T16:28:03.007325304+08:00",
  "created_at": "2025-12-11T16:28:02.624634261+08:00"
}
```

### Geo Lookup

The server loads IP geolocation data from the [ip-location-db](https://github.com/sapics/ip-location-db) project:
- `geo-whois-asn-country-ipv4-num` - Country codes
- `asn-ipv4-num` - ASN and network names

Download (or refresh) them with the built-in helper:

```bash
./nodestatus -update-geo                   # into ./data as .csv.zst (~7 MB), skips files < 2 days old
./nodestatus -update-geo -force            # always re-download
./nodestatus -update-geo -geo-format csv   # plain CSV (~30 MB)
./nodestatus -update-geo -geo-dir /path    # custom directory
```

In server mode the data is kept fresh automatically: the server checks once an hour (and at startup), and re-downloads the files once they are older than `-geo-update-interval` (default `48h`; `0` disables). It updates the files it loaded (or downloads into `./data` if none were found), then reloads them and re-resolves country/ASN for every node. The schedule follows the files' modification times, so restarts don't reset it.

Downloads are checked, then written to a temporary file and renamed into place, so a failed download never replaces a good file.

The lookup code lives in `internal/fastip2c`. It reads `.csv`, `.csv.zst`/`.zst`/`.zstd` and gzip files, and searches these directories in order: `.`, `./data`, `.fastip2c`, `~/.local/share/fastip2c`, `~/.local/fastip2c`, `~/.share/fastip2c`, `~/.fastip2c`, `/usr/share`, `/usr/local/share`. In each directory the zstd files take priority over `.csv`.

If these files are present, each node will show:
- Country code (e.g., US, DE, CA)
- ASN number
- Network/ISP name

---

## CLI Mode

For quick one-off checks without persistence:

```bash
./nodestatus (-nodes <node1,node2,...> | -file <path>) [options]
```

### CLI Options

| Option | Default | Description |
|--------|---------|-------------|
| `-nodes` | | Comma-separated list of node addresses |
| `-file` | | File containing node addresses (one per line) |
| `-workers` | 10 | Number of parallel workers |
| `-timeout` | 10 | Connection timeout in seconds |
| `-network` | mainnet | Network: mainnet, testnet, or regtest |
| `-format` | table | Output format: table or json |

### Node File Format

One address per line. Empty lines and lines starting with `#` are ignored:

```
# Production nodes
192.168.1.1:8234
192.168.1.2

# Test nodes
node1.example.com
[2001:db8::1]:8234
```

### CLI Examples

```bash
# Check multiple nodes
./nodestatus -nodes 192.168.1.1,192.168.1.2:8234

# IPv6 addresses
./nodestatus -nodes "[::1]:8234,[2001:db8::1]"

# Read nodes from file
./nodestatus -file nodes.txt

# JSON output
./nodestatus -file nodes.txt -format json

# Testnet with custom timeout
./nodestatus -nodes 192.168.1.1 -network testnet -timeout 5
```

### CLI Output

Table format:
```
ADDRESS                                       STATUS     USER AGENT                HEIGHT     LATENCY    SERVICES
------------------------------------------------------------------------------------------------------------------------
127.0.0.1:8234                                OK         /JunoCash:0.9.1/          34696      0ms        NETWORK,BLOOM
192.168.1.1:8234                              FAIL       connect: dial tcp 192.168.1.1:8234: i/o timeout
------------------------------------------------------------------------------------------------------------------------
Summary: 1/2 nodes reachable
```

---

## Integration

Use in other Go programs:

```go
import "github.com/junocash/nodestatus"

// Create a checker
checker := NewStatusChecker("mainnet", 10, 10*time.Second)

// Check multiple nodes in parallel
results := checker.CheckNodes([]string{"node1:8234", "node2:8234"})

// Or check a single node
status := checker.CheckNode("node1:8234")
```

### NodeStatus struct

```go
type NodeStatus struct {
    Address     string  // Node address
    Version     int32   // Protocol version
    UserAgent   string  // User agent string
    BlockHeight int32   // Current block height
    Services    uint64  // Service flags
    Reachable   bool    // Whether node was reachable
    Error       string  // Error message if not reachable
    Latency     int64   // Connection latency in milliseconds
}
```

## Exit Codes

- `0` - All nodes reachable (CLI mode) / Clean shutdown (server mode)
- `1` - One or more nodes unreachable (CLI mode) / Error (server mode)
