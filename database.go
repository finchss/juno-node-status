package main

import (
	"database/sql"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Node represents a node stored in the database
type Node struct {
	ID          int64     `json:"id"`
	Address     string    `json:"address"`
	Network     string    `json:"network"`
	Version     int32     `json:"version"`
	UserAgent   string    `json:"user_agent"`
	BlockHeight int32     `json:"block_height"`
	Services    uint64    `json:"services"`
	Reachable   bool      `json:"reachable"`
	Error       string    `json:"error,omitempty"`
	Latency     int64     `json:"latency_ms"`
	Country     string    `json:"country"`
	ASN         string    `json:"asn"`
	NetName     string    `json:"net_name"`
	LastChecked time.Time `json:"last_checked"`
	CreatedAt   time.Time `json:"created_at"`
}

// Database handles all database operations with serialized access
type Database struct {
	db *sql.DB
	mu sync.RWMutex
}

// NewDatabase creates a new database connection with WAL mode
func NewDatabase(dbPath string) (*Database, error) {
	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_time_format=sqlite")
	if err != nil {
		return nil, err
	}

	// Set connection pool settings for WAL mode
	db.SetMaxOpenConns(1) // SQLite works best with single writer
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(time.Hour)

	database := &Database{db: db}

	if err := database.initialize(); err != nil {
		db.Close()
		return nil, err
	}

	return database, nil
}

// initialize creates the database schema
func (d *Database) initialize() error {
	schema := `
	CREATE TABLE IF NOT EXISTS nodes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		address TEXT NOT NULL UNIQUE,
		network TEXT NOT NULL DEFAULT 'mainnet',
		version INTEGER DEFAULT 0,
		user_agent TEXT DEFAULT '',
		block_height INTEGER DEFAULT 0,
		services INTEGER DEFAULT 0,
		reachable INTEGER DEFAULT 0,
		error TEXT DEFAULT '',
		latency_ms INTEGER DEFAULT 0,
		country TEXT DEFAULT '',
		asn TEXT DEFAULT '',
		net_name TEXT DEFAULT '',
		last_checked DATETIME,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);

	CREATE INDEX IF NOT EXISTS idx_nodes_address ON nodes(address);
	CREATE INDEX IF NOT EXISTS idx_nodes_network ON nodes(network);
	CREATE INDEX IF NOT EXISTS idx_nodes_reachable ON nodes(reachable);
	`

	_, err := d.db.Exec(schema)
	if err != nil {
		return err
	}

	// Add columns if they don't exist (for existing databases)
	d.db.Exec("ALTER TABLE nodes ADD COLUMN country TEXT DEFAULT ''")
	d.db.Exec("ALTER TABLE nodes ADD COLUMN asn TEXT DEFAULT ''")
	d.db.Exec("ALTER TABLE nodes ADD COLUMN net_name TEXT DEFAULT ''")

	return nil
}

// Close closes the database connection
func (d *Database) Close() error {
	return d.db.Close()
}

// AddNode adds a new node to the database
func (d *Database) AddNode(address, network string) (*Node, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	result, err := d.db.Exec(
		"INSERT INTO nodes (address, network, created_at) VALUES (?, ?, ?)",
		address, network, time.Now(),
	)
	if err != nil {
		return nil, err
	}

	id, err := result.LastInsertId()
	if err != nil {
		return nil, err
	}

	return d.getNodeByID(id)
}

// GetNode retrieves a node by ID
func (d *Database) GetNode(id int64) (*Node, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.getNodeByID(id)
}

func (d *Database) getNodeByID(id int64) (*Node, error) {
	node := &Node{}
	var lastChecked sql.NullTime
	var createdAt sql.NullTime

	err := d.db.QueryRow(`
		SELECT id, address, network, version, user_agent, block_height,
		       services, reachable, error, latency_ms, country, asn, net_name,
		       last_checked, created_at
		FROM nodes WHERE id = ?
	`, id).Scan(
		&node.ID, &node.Address, &node.Network, &node.Version, &node.UserAgent,
		&node.BlockHeight, &node.Services, &node.Reachable, &node.Error,
		&node.Latency, &node.Country, &node.ASN, &node.NetName,
		&lastChecked, &createdAt,
	)
	if err != nil {
		return nil, err
	}

	if lastChecked.Valid {
		node.LastChecked = lastChecked.Time
	}
	if createdAt.Valid {
		node.CreatedAt = createdAt.Time
	}

	return node, nil
}

// GetNodeByAddress retrieves a node by its address
func (d *Database) GetNodeByAddress(address string) (*Node, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	node := &Node{}
	var lastChecked sql.NullTime
	var createdAt sql.NullTime

	err := d.db.QueryRow(`
		SELECT id, address, network, version, user_agent, block_height,
		       services, reachable, error, latency_ms, country, asn, net_name,
		       last_checked, created_at
		FROM nodes WHERE address = ?
	`, address).Scan(
		&node.ID, &node.Address, &node.Network, &node.Version, &node.UserAgent,
		&node.BlockHeight, &node.Services, &node.Reachable, &node.Error,
		&node.Latency, &node.Country, &node.ASN, &node.NetName,
		&lastChecked, &createdAt,
	)
	if err != nil {
		return nil, err
	}

	if lastChecked.Valid {
		node.LastChecked = lastChecked.Time
	}
	if createdAt.Valid {
		node.CreatedAt = createdAt.Time
	}

	return node, nil
}

// GetAllNodes retrieves all nodes from the database
func (d *Database) GetAllNodes() ([]*Node, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	rows, err := d.db.Query(`
		SELECT id, address, network, version, user_agent, block_height,
		       services, reachable, error, latency_ms, country, asn, net_name,
		       last_checked, created_at
		FROM nodes ORDER BY id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var nodes []*Node
	for rows.Next() {
		node := &Node{}
		var lastChecked sql.NullTime
		var createdAt sql.NullTime

		err := rows.Scan(
			&node.ID, &node.Address, &node.Network, &node.Version, &node.UserAgent,
			&node.BlockHeight, &node.Services, &node.Reachable, &node.Error,
			&node.Latency, &node.Country, &node.ASN, &node.NetName,
			&lastChecked, &createdAt,
		)
		if err != nil {
			return nil, err
		}

		if lastChecked.Valid {
			node.LastChecked = lastChecked.Time
		}
		if createdAt.Valid {
			node.CreatedAt = createdAt.Time
		}

		nodes = append(nodes, node)
	}

	return nodes, rows.Err()
}

// GetNodesByNetwork retrieves all nodes for a specific network
func (d *Database) GetNodesByNetwork(network string) ([]*Node, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	rows, err := d.db.Query(`
		SELECT id, address, network, version, user_agent, block_height,
		       services, reachable, error, latency_ms, country, asn, net_name,
		       last_checked, created_at
		FROM nodes WHERE network = ? ORDER BY id
	`, network)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var nodes []*Node
	for rows.Next() {
		node := &Node{}
		var lastChecked sql.NullTime
		var createdAt sql.NullTime

		err := rows.Scan(
			&node.ID, &node.Address, &node.Network, &node.Version, &node.UserAgent,
			&node.BlockHeight, &node.Services, &node.Reachable, &node.Error,
			&node.Latency, &node.Country, &node.ASN, &node.NetName,
			&lastChecked, &createdAt,
		)
		if err != nil {
			return nil, err
		}

		if lastChecked.Valid {
			node.LastChecked = lastChecked.Time
		}
		if createdAt.Valid {
			node.CreatedAt = createdAt.Time
		}

		nodes = append(nodes, node)
	}

	return nodes, rows.Err()
}

// UpdateNodeStatus updates the status of a node after checking
func (d *Database) UpdateNodeStatus(id int64, status NodeStatus) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	_, err := d.db.Exec(`
		UPDATE nodes SET
			version = ?,
			user_agent = ?,
			block_height = ?,
			services = ?,
			reachable = ?,
			error = ?,
			latency_ms = ?,
			last_checked = ?
		WHERE id = ?
	`,
		status.Version, status.UserAgent, status.BlockHeight,
		status.Services, status.Reachable, status.Error,
		status.Latency, time.Now(), id,
	)
	return err
}

// UpdateNodeGeoInfo updates the geo information for a node
func (d *Database) UpdateNodeGeoInfo(id int64, country, asn, netName string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	_, err := d.db.Exec(`
		UPDATE nodes SET country = ?, asn = ?, net_name = ? WHERE id = ?
	`, country, asn, netName, id)
	return err
}

// DeleteNode removes a node from the database
func (d *Database) DeleteNode(id int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	result, err := d.db.Exec("DELETE FROM nodes WHERE id = ?", id)
	if err != nil {
		return err
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}

	return nil
}

// GetAddresses returns all node addresses for status checking
func (d *Database) GetAddresses() ([]string, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	rows, err := d.db.Query("SELECT address FROM nodes")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var addresses []string
	for rows.Next() {
		var addr string
		if err := rows.Scan(&addr); err != nil {
			return nil, err
		}
		addresses = append(addresses, addr)
	}

	return addresses, rows.Err()
}

// GetNodeIDByAddress returns the node ID for a given address
func (d *Database) GetNodeIDByAddress(address string) (int64, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	var id int64
	err := d.db.QueryRow("SELECT id FROM nodes WHERE address = ?", address).Scan(&id)
	return id, err
}
