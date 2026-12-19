package main

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// installConfig holds the settings for -install. The defaults target a
// Debian system running systemd.
type installConfig struct {
	User    string
	Group   string
	Service string
	WorkDir string
	BinPath string
	NoStart bool
	DryRun  bool

	// Passed to the service's ExecStart.
	Listen   string
	DBPath   string
	Interval int
	Network  string
	Workers  int
	Timeout  int
	GeoEvery time.Duration
}

const (
	defaultInstallUser    = "jns"
	defaultInstallService = "jns"
	defaultInstallWorkDir = "/var/lib/juno-node-status"
	defaultInstallBin     = "/usr/local/bin/juno-node-status"
	defaultInstallListen  = "127.0.0.1:8082"
)

func runInstall(c installConfig) error {
	if runtime.GOOS != "linux" && !c.DryRun {
		return fmt.Errorf("-install supports Linux (Debian with systemd) only; use -dry-run to preview")
	}
	if !c.DryRun && os.Geteuid() != 0 {
		return fmt.Errorf("-install must be run as root (try sudo)")
	}
	if !c.DryRun {
		if _, err := os.Stat("/run/systemd/system"); err != nil {
			return fmt.Errorf("systemd does not appear to be running on this system")
		}
	}
	if c.DBPath == "" {
		c.DBPath = filepath.Join(c.WorkDir, "nodestatus.db")
	}
	for name, v := range map[string]string{
		"-user": c.User, "-group": c.Group, "-service": c.Service,
		"-workdir": c.WorkDir, "-bin": c.BinPath, "-listen": c.Listen, "-db": c.DBPath, "-network": c.Network,
	} {
		if v == "" || strings.ContainsAny(v, " \t\n\"'\\$%;") {
			return fmt.Errorf("invalid value for %s: %q", name, v)
		}
	}
	for name, p := range map[string]string{"-workdir": c.WorkDir, "-bin": c.BinPath, "-db": c.DBPath} {
		if !filepath.IsAbs(p) {
			return fmt.Errorf("%s must be an absolute path: %q", name, p)
		}
	}

	in := &installer{dry: c.DryRun}
	dataDir := filepath.Join(c.WorkDir, "data")
	unitPath := "/etc/systemd/system/" + c.Service + ".service"

	// 1. Group and user.
	if _, err := user.LookupGroup(c.Group); err == nil {
		log.Printf("✔ group %s exists", c.Group)
	} else if err := in.run("groupadd", "--system", c.Group); err != nil {
		return err
	}
	if _, err := user.Lookup(c.User); err == nil {
		log.Printf("✔ user %s exists", c.User)
	} else if err := in.run("useradd", "--system", "--gid", c.Group,
		"--home-dir", c.WorkDir, "--no-create-home",
		"--shell", "/usr/sbin/nologin", "--comment", "Juno node status", c.User); err != nil {
		return err
	}

	// 2. Working directory.
	dirs := []string{c.WorkDir, dataDir}
	if dbDir := filepath.Dir(c.DBPath); dbDir != c.WorkDir && dbDir != dataDir {
		dirs = append(dirs, dbDir)
	}
	for _, d := range dirs {
		if err := in.mkdir(d, 0o750); err != nil {
			return err
		}
	}

	// 3. Binary.
	if err := in.installBinary(c.BinPath); err != nil {
		return err
	}

	// 4. Initial geo databases.
	log.Printf("→ downloading geo databases into %s", dataDir)
	if !c.DryRun {
		if _, err := updateGeoData(dataDir, "zst", defaultGeoMaxAge); err != nil {
			return fmt.Errorf("geo data download: %w", err)
		}
	}

	// 5. Ownership (after the download, so the data files belong to the service user).
	if err := in.run("chown", "-R", c.User+":"+c.Group, c.WorkDir); err != nil {
		return err
	}
	if dbDir := filepath.Dir(c.DBPath); !strings.HasPrefix(dbDir+"/", c.WorkDir+"/") {
		if err := in.run("chown", c.User+":"+c.Group, dbDir); err != nil {
			return err
		}
	}

	// 6. systemd unit.
	if err := in.writeFile(unitPath, []byte(systemdUnit(c)), 0o644); err != nil {
		return err
	}
	if err := in.run("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if c.NoStart {
		if err := in.run("systemctl", "enable", c.Service); err != nil {
			return err
		}
		log.Printf("✅ installed; start with: systemctl start %s", c.Service)
		return nil
	}
	if err := in.run("systemctl", "enable", c.Service); err != nil {
		return err
	}
	if err := in.run("systemctl", "restart", c.Service); err != nil {
		return err
	}
	log.Printf("✅ installed and started %s; web UI on http://%s", c.Service, c.Listen)
	log.Printf("   status: systemctl status %s    logs: journalctl -u %s -f", c.Service, c.Service)
	return nil
}

func systemdUnit(c installConfig) string {
	args := []string{
		c.BinPath, "-serve",
		"-listen", c.Listen,
		"-db", c.DBPath,
		"-interval", strconv.Itoa(c.Interval),
		"-network", c.Network,
		"-workers", strconv.Itoa(c.Workers),
		"-timeout", strconv.Itoa(c.Timeout),
		"-geo-update-interval", c.GeoEvery.String(),
	}
	readWrite := c.WorkDir
	// Fix ownership before each start ("+" runs it as root, outside the sandbox).
	preStart := fmt.Sprintf("ExecStartPre=+/bin/chown -R %s:%s %s", c.User, c.Group, c.WorkDir)
	if dbDir := filepath.Dir(c.DBPath); !strings.HasPrefix(dbDir+"/", c.WorkDir+"/") {
		readWrite += " " + dbDir
		preStart += fmt.Sprintf("\nExecStartPre=+/bin/chown %s:%s %s", c.User, c.Group, dbDir)
	}
	return fmt.Sprintf(`[Unit]
Description=Juno node status monitor
Wants=network-online.target
After=network-online.target

[Service]
Type=simple
User=%s
Group=%s
WorkingDirectory=%s
%s
ExecStart=%s
Restart=on-failure
RestartSec=5

# Hardening
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
ReadWritePaths=%s

[Install]
WantedBy=multi-user.target
`, c.User, c.Group, c.WorkDir, preStart, strings.Join(args, " "), readWrite)
}

// installer performs (or, in dry-run mode, prints) each install step.
type installer struct{ dry bool }

func (in *installer) run(name string, args ...string) error {
	log.Printf("→ %s %s", name, strings.Join(args, " "))
	if in.dry {
		return nil
	}
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (in *installer) mkdir(dir string, mode os.FileMode) error {
	log.Printf("→ mkdir -p %s", dir)
	if in.dry {
		return nil
	}
	if err := os.MkdirAll(dir, mode); err != nil {
		return err
	}
	return os.Chmod(dir, mode)
}

func (in *installer) writeFile(path string, data []byte, mode os.FileMode) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		log.Printf("✔ %s is up-to-date", path)
		return nil
	}
	log.Printf("→ write %s", path)
	if in.dry {
		fmt.Printf("----- %s -----\n%s-----\n", path, data)
		return nil
	}
	return writeFileAtomic(path, mode, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

// installBinary copies the running executable to dst (unless it already is dst).
func (in *installer) installBinary(dst string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(dst); err == nil && real == self {
		log.Printf("✔ %s is the running binary", dst)
		return nil
	}
	log.Printf("→ install %s → %s", self, dst)
	if in.dry {
		return nil
	}
	src, err := os.Open(self)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(dst, 0o755, func(w io.Writer) error {
		_, err := io.Copy(w, src)
		return err
	})
}

// writeFileAtomic writes via a temp file in the same directory and renames it
// into place, so a running binary or live unit file is never half-written.
func writeFileAtomic(path string, mode os.FileMode, write func(io.Writer) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := write(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
