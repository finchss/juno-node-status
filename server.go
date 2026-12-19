package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/junocash/nodestatus/internal/fastip2c"
)

// Server represents the web server
type Server struct {
	db            *Database
	checker       *StatusChecker
	geo           *fastip2c.FastIp2C
	geoMu         sync.RWMutex
	httpServer    *http.Server
	checkInterval time.Duration
	stopChan      chan struct{}

	// geoUpdateInterval > 0 enables re-downloading the geo data files
	// once they are older than this.
	geoUpdateInterval time.Duration
	wg                sync.WaitGroup
}

// NewServer creates a new web server
func NewServer(db *Database, checker *StatusChecker, geo *fastip2c.FastIp2C, addr string, checkInterval time.Duration) *Server {
	s := &Server{
		db:            db,
		checker:       checker,
		geo:           geo,
		checkInterval: checkInterval,
		stopChan:      make(chan struct{}),
	}

	mux := http.NewServeMux()

	// API routes
	mux.HandleFunc("/api/nodes", s.handleNodes)
	mux.HandleFunc("/api/nodes/", s.handleNode)
	mux.HandleFunc("/api/check", s.handleCheck)
	mux.HandleFunc("/api/refresh-geo", s.handleRefreshGeo)

	// Web UI
	mux.HandleFunc("/", s.handleIndex)

	s.httpServer = &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	return s
}

// Start starts the web server and background checker
func (s *Server) Start() error {
	// Start background checker
	s.wg.Add(1)
	go s.backgroundChecker()
	if s.geoUpdateInterval > 0 {
		s.wg.Add(1)
		go s.geoUpdater()
	}

	log.Printf("Starting server on %s", s.httpServer.Addr)
	return s.httpServer.ListenAndServe()
}

// Stop gracefully stops the server
func (s *Server) Stop() error {
	close(s.stopChan)
	s.wg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.httpServer.Shutdown(ctx)
}

// backgroundChecker periodically checks all nodes
func (s *Server) backgroundChecker() {
	defer s.wg.Done()

	// Initial check on startup
	s.checkAllNodes()

	ticker := time.NewTicker(s.checkInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopChan:
			return
		case <-ticker.C:
			s.checkAllNodes()
		}
	}
}

// checkAllNodes checks all nodes in the database
func (s *Server) checkAllNodes() {
	nodes, err := s.db.GetAllNodes()
	if err != nil {
		log.Printf("Error getting nodes: %v", err)
		return
	}

	if len(nodes) == 0 {
		return
	}

	log.Printf("Checking %d nodes...", len(nodes))

	for _, node := range nodes {
		status := s.checker.CheckNode(node.Address)
		if err := s.db.UpdateNodeStatus(node.ID, status); err != nil {
			log.Printf("Error updating node %d: %v", node.ID, err)
		}
	}

	log.Printf("Finished checking %d nodes", len(nodes))
}

// API Handlers

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.getNodes(w, r)
	case http.MethodPost:
		s.addNode(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleNode(w http.ResponseWriter, r *http.Request) {
	// Extract ID from path /api/nodes/{id}
	path := strings.TrimPrefix(r.URL.Path, "/api/nodes/")
	id, err := strconv.ParseInt(path, 10, 64)
	if err != nil {
		http.Error(w, "Invalid node ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.getNode(w, r, id)
	case http.MethodDelete:
		s.deleteNode(w, r, id)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) getNodes(w http.ResponseWriter, r *http.Request) {
	network := r.URL.Query().Get("network")

	var nodes []*Node
	var err error

	if network != "" {
		nodes, err = s.db.GetNodesByNetwork(network)
	} else {
		nodes, err = s.db.GetAllNodes()
	}

	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(nodes)
}

func (s *Server) getNode(w http.ResponseWriter, r *http.Request, id int64) {
	node, err := s.db.GetNode(id)
	if err != nil {
		http.Error(w, "Node not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(node)
}

type addNodeRequest struct {
	Address string `json:"address"`
	Network string `json:"network"`
}

func (s *Server) addNode(w http.ResponseWriter, r *http.Request) {
	var req addNodeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if req.Address == "" {
		http.Error(w, "Address is required", http.StatusBadRequest)
		return
	}

	if req.Network == "" {
		req.Network = "mainnet"
	}

	// Normalize the address
	var defaultPort int
	switch req.Network {
	case "testnet":
		defaultPort = TestnetPort
	case "regtest":
		defaultPort = RegtestPort
	default:
		defaultPort = MainnetPort
	}
	req.Address = normalizeAddress(req.Address, defaultPort)

	// Check if node already exists
	existing, _ := s.db.GetNodeByAddress(req.Address)
	if existing != nil {
		http.Error(w, "Node already exists", http.StatusConflict)
		return
	}

	node, err := s.db.AddNode(req.Address, req.Network)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Look up geo info
	s.geoMu.RLock()
	geo := s.geo
	s.geoMu.RUnlock()
	if geo != nil {
		if ip := extractIP(req.Address); ip != "" {
			country, asn, netName := geo.GetAll(ip)
			s.db.UpdateNodeGeoInfo(node.ID, country, asn, netName)
			node.Country = country
			node.ASN = asn
			node.NetName = netName
		}
	}

	// Check the node immediately
	go func() {
		status := s.checker.CheckNode(node.Address)
		s.db.UpdateNodeStatus(node.ID, status)
	}()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(node)
}

func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request, id int64) {
	if err := s.db.DeleteNode(id); err != nil {
		http.Error(w, "Node not found", http.StatusNotFound)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	go s.checkAllNodes()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "check started"})
}

// handleRefreshGeo reloads the ip2c data files and re-resolves
// country/ASN/network for every node in the database.
func (s *Server) handleRefreshGeo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Reload the geo database from disk so updated data files are picked up
	s.reloadGeo()

	updated, failed, err := s.reresolveGeo()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]int{"updated": updated, "failed": failed})
}

// reloadGeo loads the geo databases from disk, keeping the current data if
// that fails.
func (s *Server) reloadGeo() {
	newGeo, err := fastip2c.NewReallyEasy()
	if err != nil {
		log.Printf("Geo database reload failed, keeping current data: %v", err)
		return
	}
	s.geoMu.Lock()
	s.geo = newGeo
	s.geoMu.Unlock()
	log.Printf("Reloaded geo database: %d country entries, %d ASN entries",
		newGeo.GetNumCountryItems(), newGeo.GetNumAsnItems())
}

// reresolveGeo updates country/ASN/network for every node in the database.
func (s *Server) reresolveGeo() (updated, failed int, err error) {
	s.geoMu.RLock()
	geo := s.geo
	s.geoMu.RUnlock()

	if geo == nil || geo.GetNumCountryItems() == 0 {
		return 0, 0, fmt.Errorf("geo database not loaded")
	}

	nodes, err := s.db.GetAllNodes()
	if err != nil {
		return 0, 0, err
	}

	for _, node := range nodes {
		ip := extractIP(node.Address)
		if ip == "" {
			continue
		}
		country, asn, netName := geo.GetAll(ip)
		if err := s.db.UpdateNodeGeoInfo(node.ID, country, asn, netName); err != nil {
			log.Printf("Error updating geo info for node %d: %v", node.ID, err)
			failed++
		} else {
			updated++
		}
	}

	log.Printf("Geo refresh: updated %d nodes (%d failed)", updated, failed)
	return updated, failed, nil
}

// geoUpdater checks the geo data files hourly (and at startup) and
// re-downloads them once they are older than geoUpdateInterval. File ages
// are taken from their modification times, so restarts don't reset the
// schedule. After a download the data is reloaded and every node's
// country/ASN is re-resolved.
func (s *Server) geoUpdater() {
	defer s.wg.Done()

	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		s.updateGeoIfStale()
		select {
		case <-s.stopChan:
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) updateGeoIfStale() {
	// Update the files that are in use; with none loaded, fetch into ./data
	// (one of the directories fastip2c searches).
	dir, format := "data", "zst"
	s.geoMu.RLock()
	if s.geo != nil {
		loaded := s.geo.LoadedCountryDb()
		dir = filepath.Dir(loaded)
		if strings.HasSuffix(loaded, ".csv") {
			format = "csv"
		}
	}
	s.geoMu.RUnlock()

	n, err := updateGeoData(dir, format, s.geoUpdateInterval)
	if err != nil {
		log.Printf("Geo data update: %v", err)
	}
	if n == 0 {
		return
	}
	s.reloadGeo()
	if _, _, err := s.reresolveGeo(); err != nil {
		log.Printf("Geo refresh failed: %v", err)
	}
}

// extractIP extracts the IP address from a host:port string
func extractIP(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	// Remove brackets from IPv6
	host = strings.Trim(host, "[]")
	return host
}

// Web UI Handler

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, indexHTML)
}

const indexHTML = `<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>Node Status Monitor</title>
    <style>
        * {
            box-sizing: border-box;
            margin: 0;
            padding: 0;
        }
        body {
            font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, Oxygen, Ubuntu, sans-serif;
            background: #1a1a2e;
            color: #eee;
            min-height: 100vh;
            padding: 20px;
        }
        .container {
            max-width: 1400px;
            margin: 0 auto;
        }
        h1 {
            text-align: center;
            margin-bottom: 30px;
            color: #00d4ff;
        }
        .controls {
            display: flex;
            gap: 10px;
            margin-bottom: 20px;
            flex-wrap: wrap;
        }
        .controls input {
            flex: 1;
            min-width: 200px;
            padding: 12px 16px;
            border: 1px solid #333;
            border-radius: 8px;
            background: #16213e;
            color: #eee;
            font-size: 14px;
        }
        .controls select {
            padding: 12px 16px;
            border: 1px solid #333;
            border-radius: 8px;
            background: #16213e;
            color: #eee;
            font-size: 14px;
        }
        .controls button {
            padding: 12px 24px;
            border: none;
            border-radius: 8px;
            cursor: pointer;
            font-size: 14px;
            font-weight: 600;
            transition: transform 0.1s, opacity 0.2s;
        }
        .controls button:hover {
            transform: translateY(-1px);
        }
        .controls button:active {
            transform: translateY(0);
        }
        .btn-add {
            background: #00d4ff;
            color: #1a1a2e;
        }
        .btn-refresh {
            background: #6c5ce7;
            color: #fff;
        }
        .btn-check {
            background: #00b894;
            color: #fff;
        }
        .btn-geo {
            background: #fdcb6e;
            color: #1a1a2e;
        }
        .btn-geo:disabled {
            opacity: 0.5;
            cursor: wait;
            transform: none;
        }
        .stats {
            display: flex;
            gap: 20px;
            margin-bottom: 20px;
            flex-wrap: wrap;
        }
        .stat-card {
            background: #16213e;
            padding: 20px;
            border-radius: 12px;
            flex: 1;
            min-width: 150px;
            text-align: center;
        }
        .stat-card .value {
            font-size: 36px;
            font-weight: bold;
            color: #00d4ff;
        }
        .stat-card .label {
            color: #888;
            margin-top: 5px;
        }
        .stat-card.online .value {
            color: #00b894;
        }
        .stat-card.offline .value {
            color: #ff6b6b;
        }
        table {
            width: 100%;
            border-collapse: collapse;
            background: #16213e;
            border-radius: 12px;
            overflow: hidden;
        }
        th, td {
            padding: 15px;
            text-align: left;
            border-bottom: 1px solid #333;
        }
        th {
            background: #0f3460;
            color: #00d4ff;
            font-weight: 600;
            text-transform: uppercase;
            font-size: 12px;
            letter-spacing: 1px;
        }
        th.sortable {
            cursor: pointer;
            user-select: none;
            position: relative;
            padding-right: 25px;
        }
        th.sortable:hover {
            background: #1a4a7a;
        }
        th.sortable::after {
            content: '\2195';
            position: absolute;
            right: 8px;
            opacity: 0.3;
        }
        th.sortable.asc::after {
            content: '\25B2';
            opacity: 1;
        }
        th.sortable.desc::after {
            content: '\25BC';
            opacity: 1;
        }
        tr:hover {
            background: #1f3a5f;
        }
        .status {
            display: inline-block;
            padding: 4px 12px;
            border-radius: 20px;
            font-size: 12px;
            font-weight: 600;
        }
        .status.online {
            background: rgba(0, 184, 148, 0.2);
            color: #00b894;
        }
        .status.offline {
            background: rgba(255, 107, 107, 0.2);
            color: #ff6b6b;
        }
        .status.unknown {
            background: rgba(136, 136, 136, 0.2);
            color: #888;
        }
        .btn-delete {
            background: #ff6b6b;
            color: #fff;
            border: none;
            padding: 6px 12px;
            border-radius: 6px;
            cursor: pointer;
            font-size: 12px;
        }
        .btn-delete:hover {
            background: #ee5a5a;
        }
        .error-text {
            color: #ff6b6b;
            font-size: 12px;
            max-width: 200px;
            overflow: hidden;
            text-overflow: ellipsis;
            white-space: nowrap;
        }
        .user-agent {
            font-family: monospace;
            font-size: 12px;
            color: #aaa;
        }
        .net-name {
            font-size: 12px;
            color: #aaa;
            max-width: 150px;
            display: inline-block;
            overflow: hidden;
            text-overflow: ellipsis;
            white-space: nowrap;
        }
        .empty-state {
            text-align: center;
            padding: 60px 20px;
            color: #666;
        }
        .empty-state h3 {
            margin-bottom: 10px;
            color: #888;
        }
        .time-ago {
            color: #666;
            font-size: 12px;
        }
        @media (max-width: 768px) {
            table, thead, tbody, th, td, tr {
                display: block;
            }
            thead tr {
                display: none;
            }
            tr {
                margin-bottom: 15px;
                border-radius: 8px;
            }
            td {
                padding: 10px 15px;
                position: relative;
                padding-left: 50%;
            }
            td:before {
                content: attr(data-label);
                position: absolute;
                left: 15px;
                color: #888;
                font-size: 12px;
            }
        }
    </style>
</head>
<body>
    <div class="container">
        <h1>Node Status Monitor</h1>

        <div class="controls">
            <input type="text" id="nodeAddress" placeholder="Enter node address (e.g., 192.168.1.1:8234)">
            <select id="nodeNetwork">
                <option value="mainnet">Mainnet</option>
                <option value="testnet">Testnet</option>
                <option value="regtest">Regtest</option>
            </select>
            <button class="btn-add" onclick="addNode()">Add Node</button>
            <button class="btn-refresh" onclick="loadNodes()">Refresh</button>
            <button class="btn-check" onclick="triggerCheck()">Check All</button>
            <button class="btn-geo" id="btnRefreshGeo" onclick="refreshGeo()">Refresh Geo</button>
        </div>

        <div class="stats">
            <div class="stat-card">
                <div class="value" id="totalNodes">0</div>
                <div class="label">Total Nodes</div>
            </div>
            <div class="stat-card online">
                <div class="value" id="onlineNodes">0</div>
                <div class="label">Online</div>
            </div>
            <div class="stat-card offline">
                <div class="value" id="offlineNodes">0</div>
                <div class="label">Offline</div>
            </div>
        </div>

        <table>
            <thead>
                <tr>
                    <th class="sortable" data-sort="address" onclick="sortBy('address')">Address</th>
                    <th class="sortable" data-sort="country" onclick="sortBy('country')">Country</th>
                    <th class="sortable" data-sort="net_name" onclick="sortBy('net_name')">Network</th>
                    <th class="sortable" data-sort="status" onclick="sortBy('status')">Status</th>
                    <th class="sortable" data-sort="user_agent" onclick="sortBy('user_agent')">User Agent</th>
                    <th class="sortable" data-sort="block_height" onclick="sortBy('block_height')">Height</th>
                    <th class="sortable" data-sort="latency_ms" onclick="sortBy('latency_ms')">Latency</th>
                    <th class="sortable" data-sort="last_checked" onclick="sortBy('last_checked')">Last Check</th>
                    <th>Actions</th>
                </tr>
            </thead>
            <tbody id="nodesTable">
            </tbody>
        </table>
    </div>

    <script>
        let nodesData = [];
        let sortField = 'address';
        let sortDir = 'asc';

        function sortBy(field) {
            if (sortField === field) {
                sortDir = sortDir === 'asc' ? 'desc' : 'asc';
            } else {
                sortField = field;
                sortDir = 'asc';
            }
            updateSortIndicators();
            renderNodes();
        }

        function updateSortIndicators() {
            document.querySelectorAll('th.sortable').forEach(th => {
                th.classList.remove('asc', 'desc');
                if (th.dataset.sort === sortField) {
                    th.classList.add(sortDir);
                }
            });
        }

        function getSortValue(node, field) {
            switch (field) {
                case 'status':
                    if (node.last_checked === '0001-01-01T00:00:00Z') return 0;
                    return node.reachable ? 2 : 1;
                case 'last_checked':
                    if (!node.last_checked || node.last_checked === '0001-01-01T00:00:00Z') return 0;
                    return new Date(node.last_checked).getTime();
                case 'block_height':
                case 'latency_ms':
                case 'services':
                    return node[field] || 0;
                default:
                    return (node[field] || '').toString().toLowerCase();
            }
        }

        function sortNodes(nodes) {
            return [...nodes].sort((a, b) => {
                let aVal = getSortValue(a, sortField);
                let bVal = getSortValue(b, sortField);
                let cmp = 0;
                if (typeof aVal === 'number' && typeof bVal === 'number') {
                    cmp = aVal - bVal;
                } else {
                    cmp = aVal < bVal ? -1 : (aVal > bVal ? 1 : 0);
                }
                return sortDir === 'asc' ? cmp : -cmp;
            });
        }

        function formatTimeAgo(dateStr) {
            if (!dateStr || dateStr === '0001-01-01T00:00:00Z') return 'Never';
            const date = new Date(dateStr);
            const now = new Date();
            const seconds = Math.floor((now - date) / 1000);

            if (seconds < 60) return seconds + 's ago';
            if (seconds < 3600) return Math.floor(seconds / 60) + 'm ago';
            if (seconds < 86400) return Math.floor(seconds / 3600) + 'h ago';
            return Math.floor(seconds / 86400) + 'd ago';
        }

        async function loadNodes() {
            try {
                const response = await fetch('/api/nodes');
                nodesData = await response.json() || [];
                renderNodes();
            } catch (err) {
                console.error('Error loading nodes:', err);
            }
        }

        function renderNodes() {
            const tbody = document.getElementById('nodesTable');

            if (!nodesData || nodesData.length === 0) {
                tbody.innerHTML = '<tr><td colspan="9"><div class="empty-state"><h3>No nodes configured</h3><p>Add a node address above to get started</p></div></td></tr>';
                document.getElementById('totalNodes').textContent = '0';
                document.getElementById('onlineNodes').textContent = '0';
                document.getElementById('offlineNodes').textContent = '0';
                return;
            }

            const sorted = sortNodes(nodesData);
            let online = 0, offline = 0;

            tbody.innerHTML = sorted.map(node => {
                if (node.reachable) online++;
                else if (node.last_checked && node.last_checked !== '0001-01-01T00:00:00Z') offline++;

                const statusClass = node.last_checked === '0001-01-01T00:00:00Z' ? 'unknown' : (node.reachable ? 'online' : 'offline');
                const statusText = node.last_checked === '0001-01-01T00:00:00Z' ? 'PENDING' : (node.reachable ? 'ONLINE' : 'OFFLINE');

                return ` + "`" + `
                    <tr>
                        <td data-label="Address">${node.address}<br><small style="color:#666">${node.network}</small></td>
                        <td data-label="Country">${node.country || '-'}${node.asn ? '<br><small style="color:#666">AS' + node.asn + '</small>' : ''}</td>
                        <td data-label="Network"><span class="net-name">${node.net_name || '-'}</span></td>
                        <td data-label="Status"><span class="status ${statusClass}">${statusText}</span></td>
                        <td data-label="User Agent"><span class="user-agent">${node.user_agent || '-'}</span></td>
                        <td data-label="Height">${node.reachable ? node.block_height.toLocaleString() : '-'}</td>
                        <td data-label="Latency">${node.latency_ms ? node.latency_ms + 'ms' : '-'}</td>
                        <td data-label="Last Check"><span class="time-ago">${formatTimeAgo(node.last_checked)}</span></td>
                        <td data-label="Actions">
                            <button class="btn-delete" onclick="deleteNode(${node.id})">Delete</button>
                            ${!node.reachable && node.error ? '<br><span class="error-text" title="' + node.error + '">' + node.error + '</span>' : ''}
                        </td>
                    </tr>
                ` + "`" + `;
            }).join('');

            document.getElementById('totalNodes').textContent = nodesData.length;
            document.getElementById('onlineNodes').textContent = online;
            document.getElementById('offlineNodes').textContent = offline;
        }

        async function addNode() {
            const address = document.getElementById('nodeAddress').value.trim();
            const network = document.getElementById('nodeNetwork').value;

            if (!address) {
                alert('Please enter a node address');
                return;
            }

            try {
                const response = await fetch('/api/nodes', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ address, network })
                });

                if (response.status === 409) {
                    alert('Node already exists');
                    return;
                }

                if (!response.ok) {
                    const text = await response.text();
                    alert('Error: ' + text);
                    return;
                }

                document.getElementById('nodeAddress').value = '';
                loadNodes();
            } catch (err) {
                alert('Error adding node: ' + err.message);
            }
        }

        async function deleteNode(id) {
            if (!confirm('Are you sure you want to delete this node?')) return;

            try {
                const response = await fetch('/api/nodes/' + id, { method: 'DELETE' });
                if (response.ok) {
                    loadNodes();
                } else {
                    alert('Error deleting node');
                }
            } catch (err) {
                alert('Error deleting node: ' + err.message);
            }
        }

        async function refreshGeo() {
            const btn = document.getElementById('btnRefreshGeo');
            btn.disabled = true;
            try {
                const response = await fetch('/api/refresh-geo', { method: 'POST' });
                if (!response.ok) {
                    const text = await response.text();
                    alert('Error refreshing geo info: ' + text);
                    return;
                }
                const result = await response.json();
                let msg = 'Geo info refreshed for ' + result.updated + ' node(s)';
                if (result.failed) msg += ' (' + result.failed + ' failed)';
                alert(msg);
                loadNodes();
            } catch (err) {
                alert('Error refreshing geo info: ' + err.message);
            } finally {
                btn.disabled = false;
            }
        }

        async function triggerCheck() {
            try {
                await fetch('/api/check', { method: 'POST' });
                alert('Check started - refresh in a few seconds to see results');
            } catch (err) {
                alert('Error triggering check: ' + err.message);
            }
        }

        // Add node on Enter key
        document.getElementById('nodeAddress').addEventListener('keypress', function(e) {
            if (e.key === 'Enter') addNode();
        });

        // Load nodes on page load
        loadNodes();

        // Auto-refresh every 30 seconds
        setInterval(loadNodes, 30000);
    </script>
</body>
</html>`
