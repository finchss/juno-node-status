package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/junocash/nodestatus/internal/fastip2c"
)

func main() {
	var (
		// Server mode flags
		serve         bool
		listenAddr    string
		dbPath        string
		checkInterval int
		importFile    string

		// Geo data flags
		updateGeo bool
		geoDir    string
		geoForce  bool
		geoFormat string
		geoEvery  time.Duration

		// Install flags
		install   bool
		uninstall bool
		purge     bool
		inst      installConfig

		// CLI mode flags
		nodes    string
		nodeFile string
		workers  int
		timeout  int
		network  string
		format   string
	)

	// Server mode flags
	flag.BoolVar(&serve, "serve", false, "Run as web server")
	flag.StringVar(&listenAddr, "listen", "0.0.0.0:8082", "Address to listen on (server mode)")
	flag.StringVar(&dbPath, "db", "nodestatus.db", "SQLite database path (server mode)")
	flag.IntVar(&checkInterval, "interval", 60, "Check interval in seconds (server mode)")
	flag.StringVar(&importFile, "import", "", "Import nodes from file (server mode)")

	// Geo data flags
	flag.BoolVar(&updateGeo, "update-geo", false, "Download/refresh the IP-to-country and ASN data files, then exit")
	flag.StringVar(&geoDir, "geo-dir", "data", "Directory to store geo data files (used with -update-geo)")
	flag.StringVar(&geoFormat, "geo-format", "zst", "Geo data file format: zst (compressed, ~6 MB) or csv (~30 MB) (used with -update-geo)")
	flag.DurationVar(&geoEvery, "geo-update-interval", defaultGeoMaxAge, "In server mode, re-download the geo data when it is older than this (0 disables)")
	flag.BoolVar(&geoForce, "force", false, "Re-download geo data even if files are less than 2 days old (used with -update-geo)")

	// Install flags
	flag.BoolVar(&install, "install", false, "Install as a systemd service (Debian), download geo data, and start it")
	flag.StringVar(&inst.User, "user", defaultInstallUser, "Service user, created if missing (used with -install)")
	flag.StringVar(&inst.Group, "group", defaultInstallUser, "Service group, created if missing (used with -install)")
	flag.StringVar(&inst.Service, "service", defaultInstallService, "systemd service name (used with -install)")
	flag.StringVar(&inst.WorkDir, "workdir", defaultInstallWorkDir, "Working directory for the database and geo data (used with -install)")
	flag.StringVar(&inst.BinPath, "bin", defaultInstallBin, "Where to install the binary (used with -install)")
	flag.BoolVar(&inst.NoStart, "no-start", false, "Enable the service but do not start it (used with -install)")
	flag.BoolVar(&inst.DryRun, "dry-run", false, "Print what -install/-uninstall would do without changing anything")
	flag.BoolVar(&uninstall, "uninstall", false, "Stop and remove the systemd service and binary (keeps data and user unless -purge)")
	flag.BoolVar(&purge, "purge", false, "With -uninstall, also delete the working directory (database, geo data) and the user and group")

	// CLI mode flags
	flag.StringVar(&nodes, "nodes", "", "Comma-separated list of node addresses (IPv4 or IPv6)")
	flag.StringVar(&nodeFile, "file", "", "File containing node addresses (one per line)")
	flag.IntVar(&workers, "workers", 10, "Number of parallel workers")
	flag.IntVar(&timeout, "timeout", 10, "Connection timeout in seconds")
	flag.StringVar(&network, "network", "mainnet", "Network: mainnet, testnet, or regtest")
	flag.StringVar(&format, "format", "table", "Output format: table or json (CLI mode)")

	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: %s [options]\n\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "JunoCash Node Status Monitor\n\n")
		fmt.Fprintf(os.Stderr, "Server Mode:\n")
		fmt.Fprintf(os.Stderr, "  %s -serve [-listen 0.0.0.0:8082] [-db nodestatus.db] [-interval 60]\n\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "CLI Mode:\n")
		fmt.Fprintf(os.Stderr, "  %s (-nodes <node1,node2,...> | -file <path>) [options]\n\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "Geo Data:\n")
		fmt.Fprintf(os.Stderr, "  %s -update-geo [-geo-dir data] [-geo-format zst|csv] [-force]\n\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "Install (Debian/systemd, as root):\n")
		fmt.Fprintf(os.Stderr, "  %s -install [-user jns] [-group jns] [-service jns] [-listen %s]\n", os.Args[0], defaultInstallListen)
		fmt.Fprintf(os.Stderr, "      [-workdir %s] [-bin %s] [-no-start] [-dry-run]\n", defaultInstallWorkDir, defaultInstallBin)
		fmt.Fprintf(os.Stderr, "  %s -uninstall [-purge] [-service jns] [-bin ...] [-workdir ...] [-user jns] [-group jns] [-dry-run]\n\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "Options:\n")
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nExamples:\n")
		fmt.Fprintf(os.Stderr, "  %s -serve -listen 0.0.0.0:8082 -db nodes.db\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s -nodes 192.168.1.1,192.168.1.2:8234\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s -nodes \"[::1]:8234,[2001:db8::1]\" -workers 5\n", os.Args[0])
		fmt.Fprintf(os.Stderr, "  %s -file nodes.txt -format json\n", os.Args[0])
	}

	flag.Parse()

	if install && uninstall {
		log.Fatalf("-install and -uninstall cannot be used together")
	}
	if uninstall {
		if err := runUninstall(inst, purge); err != nil {
			log.Fatalf("Uninstall failed: %v", err)
		}
		return
	}

	if install {
		set := map[string]bool{}
		flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
		inst.Listen = defaultInstallListen
		if set["listen"] {
			inst.Listen = listenAddr
		}
		if set["db"] {
			inst.DBPath = dbPath
		}
		inst.Interval, inst.Network, inst.Workers, inst.Timeout = checkInterval, network, workers, timeout
		inst.GeoEvery = geoEvery
		if err := runInstall(inst); err != nil {
			log.Fatalf("Install failed: %v", err)
		}
		return
	}

	if updateGeo {
		maxAge := defaultGeoMaxAge
		if geoForce {
			maxAge = 0
		}
		if _, err := updateGeoData(geoDir, geoFormat, maxAge); err != nil {
			log.Fatalf("Geo data update failed: %v", err)
		}
		return
	}

	if serve {
		runServer(listenAddr, dbPath, network, workers, timeout, checkInterval, importFile, geoEvery)
	} else {
		runCLI(nodes, nodeFile, network, workers, timeout, format)
	}
}

func runServer(listenAddr, dbPath, network string, workers, timeout, checkInterval int, importFile string, geoEvery time.Duration) {
	// Initialize database
	db, err := NewDatabase(dbPath)
	if err != nil {
		log.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()

	// Initialize geo lookup
	geo := initGeoLookup()

	// Import nodes from file if specified
	if importFile != "" {
		importNodes(db, importFile, network, geo)
	}

	// Create status checker
	checker := NewStatusChecker(network, workers, time.Duration(timeout)*time.Second)

	// Create and start server
	server := NewServer(db, checker, geo, listenAddr, time.Duration(checkInterval)*time.Second)
	server.geoUpdateInterval = geoEvery

	// Handle graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-sigChan
		log.Println("Shutting down...")
		server.Stop()
		os.Exit(0)
	}()

	log.Printf("Node Status Monitor")
	log.Printf("Database: %s", dbPath)
	log.Printf("Check interval: %d seconds", checkInterval)
	if geoEvery > 0 {
		log.Printf("Geo data update interval: %s", geoEvery)
	}
	log.Printf("Web UI: http://%s", listenAddr)

	if err := server.Start(); err != nil {
		log.Fatalf("Server error: %v", err)
	}
}

func runCLI(nodes, nodeFile, network string, workers, timeout int, format string) {
	if nodes == "" && nodeFile == "" {
		fmt.Fprintf(os.Stderr, "Error: -nodes or -file is required (or use -serve for server mode)\n\n")
		flag.Usage()
		os.Exit(1)
	}

	var nodeList []string

	// Add nodes from command line
	if nodes != "" {
		nodeList = append(nodeList, ParseNodeList(nodes)...)
	}

	// Add nodes from file
	if nodeFile != "" {
		fileNodes, err := readNodesFromFile(nodeFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading node file: %v\n", err)
			os.Exit(1)
		}
		nodeList = append(nodeList, fileNodes...)
	}

	if len(nodeList) == 0 {
		fmt.Fprintf(os.Stderr, "Error: no valid nodes provided\n")
		os.Exit(1)
	}

	checker := NewStatusChecker(network, workers, time.Duration(timeout)*time.Second)

	fmt.Fprintf(os.Stderr, "Checking %d node(s) with %d workers...\n", len(nodeList), workers)

	results := checker.CheckNodes(nodeList)

	switch format {
	case "json":
		outputJSON(results)
	default:
		outputTable(results)
	}

	// Exit with error code if any node failed
	for _, r := range results {
		if !r.Reachable {
			os.Exit(1)
		}
	}
}

func outputJSON(results []NodeStatus) {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	encoder.Encode(results)
}

func outputTable(results []NodeStatus) {
	// Print header
	fmt.Printf("\n%-45s %-10s %-25s %-10s %-10s %s\n",
		"ADDRESS", "STATUS", "USER AGENT", "HEIGHT", "LATENCY", "SERVICES")
	fmt.Println(repeatChar('-', 120))

	reachable := 0
	for _, r := range results {
		status := "FAIL"
		if r.Reachable {
			status = "OK"
			reachable++
		}

		userAgent := r.UserAgent
		if len(userAgent) > 25 {
			userAgent = userAgent[:22] + "..."
		}

		latency := fmt.Sprintf("%dms", r.Latency)

		if r.Reachable {
			fmt.Printf("%-45s %-10s %-25s %-10d %-10s %s\n",
				truncate(r.Address, 45),
				status,
				userAgent,
				r.BlockHeight,
				latency,
				FormatServices(r.Services))
		} else {
			errMsg := r.Error
			if len(errMsg) > 50 {
				errMsg = errMsg[:47] + "..."
			}
			fmt.Printf("%-45s %-10s %s\n",
				truncate(r.Address, 45),
				status,
				errMsg)
		}
	}

	fmt.Println(repeatChar('-', 120))
	fmt.Printf("Summary: %d/%d nodes reachable\n\n", reachable, len(results))
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}

func repeatChar(c rune, n int) string {
	result := make([]rune, n)
	for i := range result {
		result[i] = c
	}
	return string(result)
}

func initGeoLookup() *fastip2c.FastIp2C {
	fastip2c.Debug = true
	geo, err := fastip2c.NewReallyEasy()
	if err != nil {
		log.Printf("Warning: %v", err)
		return nil
	}
	if geo.GetNumCountryItems() > 0 {
		log.Printf("Loaded geo database: %d country entries, %d ASN entries",
			geo.GetNumCountryItems(), geo.GetNumAsnItems())
	} else {
		log.Printf("Warning: geo database not loaded (data files not found)")
	}
	return geo
}

func importNodes(db *Database, filePath, network string, geo *fastip2c.FastIp2C) {
	nodes, err := readNodesFromFile(filePath)
	if err != nil {
		log.Fatalf("Failed to read import file: %v", err)
	}

	// Deduplicate nodes
	seen := make(map[string]bool)
	var unique []string
	for _, node := range nodes {
		// Normalize address first
		var defaultPort int
		switch network {
		case "testnet":
			defaultPort = TestnetPort
		case "regtest":
			defaultPort = RegtestPort
		default:
			defaultPort = MainnetPort
		}
		node = normalizeAddress(node, defaultPort)

		if !seen[node] {
			seen[node] = true
			unique = append(unique, node)
		}
	}

	imported := 0
	skipped := 0
	for _, addr := range unique {
		node, err := db.AddNode(addr, network)
		if err != nil {
			// Node likely already exists
			skipped++
		} else {
			imported++
			// Look up geo info
			if geo != nil && geo.GetNumCountryItems() > 0 {
				if ip := extractIPFromAddr(addr); ip != "" {
					country, asn, netName := geo.GetAll(ip)
					db.UpdateNodeGeoInfo(node.ID, country, asn, netName)
				}
			}
		}
	}

	log.Printf("Imported %d nodes (%d skipped/duplicates) from %s", imported, skipped, filePath)
}

func extractIPFromAddr(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	host = strings.Trim(host, "[]")
	return host
}

// readNodesFromFile reads node addresses from a file, one per line.
// Empty lines and lines starting with # are ignored.
func readNodesFromFile(path string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var nodes []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		// Skip empty lines and comments
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		nodes = append(nodes, line)
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return nodes, nil
}
