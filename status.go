package main

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// NodeStatus represents the status of a single node
type NodeStatus struct {
	Address     string `json:"address"`
	Version     int32  `json:"version"`
	UserAgent   string `json:"user_agent"`
	BlockHeight int32  `json:"block_height"`
	Services    uint64 `json:"services"`
	Reachable   bool   `json:"reachable"`
	Error       string `json:"error,omitempty"`
	Latency     int64  `json:"latency_ms"`
}

// StatusChecker handles checking multiple nodes in parallel
type StatusChecker struct {
	magic          [4]byte
	userAgent      string
	connectTimeout time.Duration
	workers        int
}

// NewStatusChecker creates a new status checker
func NewStatusChecker(network string, workers int, timeout time.Duration) *StatusChecker {
	var magic [4]byte
	switch network {
	case "testnet":
		magic = TestnetMagic
	case "regtest":
		magic = RegtestMagic
	default:
		magic = MainnetMagic
	}

	return &StatusChecker{
		magic:          magic,
		userAgent:      "/NodeStatus:1.0.0/",
		connectTimeout: timeout,
		workers:        workers,
	}
}

// CheckNode checks a single node and returns its status
func (c *StatusChecker) CheckNode(addr string) NodeStatus {
	status := NodeStatus{
		Address:   addr,
		Reachable: false,
	}

	// Normalize address (add default port if missing)
	addr = normalizeAddress(addr, MainnetPort)
	status.Address = addr

	start := time.Now()

	node := NewP2PNode(c.magic, c.userAgent)
	defer node.Close()

	if err := node.Connect(addr, c.connectTimeout); err != nil {
		status.Error = fmt.Sprintf("connect: %v", err)
		status.Latency = time.Since(start).Milliseconds()
		return status
	}

	version, err := node.Handshake(c.connectTimeout)
	if err != nil {
		status.Error = fmt.Sprintf("handshake: %v", err)
		status.Latency = time.Since(start).Milliseconds()
		return status
	}

	status.Reachable = true
	status.Version = version.Version
	status.UserAgent = version.UserAgent
	status.BlockHeight = version.StartHeight
	status.Services = version.Services
	status.Latency = time.Since(start).Milliseconds()

	return status
}

// CheckNodes checks multiple nodes in parallel and returns their statuses
func (c *StatusChecker) CheckNodes(addresses []string) []NodeStatus {
	results := make([]NodeStatus, len(addresses))
	jobs := make(chan int, len(addresses))
	var wg sync.WaitGroup

	// Start workers
	for w := 0; w < c.workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				results[idx] = c.CheckNode(addresses[idx])
			}
		}()
	}

	// Send jobs
	for i := range addresses {
		jobs <- i
	}
	close(jobs)

	// Wait for all workers to complete
	wg.Wait()

	return results
}

// normalizeAddress ensures address has host:port format
func normalizeAddress(addr string, defaultPort int) string {
	addr = strings.TrimSpace(addr)

	// Check if it's an IPv6 address
	if strings.HasPrefix(addr, "[") {
		// Already bracketed IPv6
		if !strings.Contains(addr, "]:") {
			// No port, add default
			if strings.HasSuffix(addr, "]") {
				return fmt.Sprintf("%s:%d", addr, defaultPort)
			}
		}
		return addr
	}

	// Check if it contains multiple colons (unbracketed IPv6)
	if strings.Count(addr, ":") > 1 {
		// IPv6 address without brackets
		// Check if it ends with a port (last segment after : is a number)
		lastColon := strings.LastIndex(addr, ":")
		possiblePort := addr[lastColon+1:]
		if _, err := strconv.Atoi(possiblePort); err == nil && !strings.Contains(possiblePort, ":") {
			// Has port, need to bracket the IPv6 part
			ipPart := addr[:lastColon]
			return fmt.Sprintf("[%s]:%s", ipPart, possiblePort)
		}
		// No port, bracket and add default
		return fmt.Sprintf("[%s]:%d", addr, defaultPort)
	}

	// IPv4 or hostname
	if !strings.Contains(addr, ":") {
		// No port, add default
		return fmt.Sprintf("%s:%d", addr, defaultPort)
	}

	return addr
}

// ParseNodeList parses a comma-separated list of nodes
func ParseNodeList(nodeList string) []string {
	var nodes []string
	for _, node := range strings.Split(nodeList, ",") {
		node = strings.TrimSpace(node)
		if node != "" {
			nodes = append(nodes, node)
		}
	}
	return nodes
}

// FormatServices returns a human-readable service flags string
func FormatServices(services uint64) string {
	var flags []string
	if services&NodeNetwork != 0 {
		flags = append(flags, "NETWORK")
	}
	if services&NodeBloom != 0 {
		flags = append(flags, "BLOOM")
	}
	if len(flags) == 0 {
		return "NONE"
	}
	return strings.Join(flags, ",")
}

// IsIPv6 checks if an address is IPv6
func IsIPv6(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	// Remove brackets if present
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	return ip != nil && ip.To4() == nil
}
