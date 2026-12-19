package main

import (
	"fmt"
	"log"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

// runUninstall undoes -install: it stops and disables the service and
// removes the unit file and the binary. With purge it also deletes the
// working directory (database and geo data) and the service user and group.
func runUninstall(c installConfig, purge bool) error {
	if runtime.GOOS != "linux" && !c.DryRun {
		return fmt.Errorf("-uninstall supports Linux (Debian with systemd) only; use -dry-run to preview")
	}
	if !c.DryRun && os.Geteuid() != 0 {
		return fmt.Errorf("-uninstall must be run as root (try sudo)")
	}
	for name, v := range map[string]string{"-user": c.User, "-group": c.Group, "-service": c.Service} {
		if v == "" || strings.ContainsAny(v, " \t\n\"'\\$%;/") {
			return fmt.Errorf("invalid value for %s: %q", name, v)
		}
	}
	for name, p := range map[string]string{"-workdir": c.WorkDir, "-bin": c.BinPath} {
		if !filepath.IsAbs(p) || strings.ContainsAny(p, " \t\n") {
			return fmt.Errorf("%s must be an absolute path: %q", name, p)
		}
	}
	if purge {
		if err := checkSafeToDelete(c.WorkDir); err != nil {
			return err
		}
	}

	in := &installer{dry: c.DryRun}
	unitPath := "/etc/systemd/system/" + c.Service + ".service"

	// 1. Service.
	if exists(unitPath) {
		in.runOptional("systemctl", "disable", "--now", c.Service)
		if err := in.remove(unitPath); err != nil {
			return err
		}
		if err := in.run("systemctl", "daemon-reload"); err != nil {
			return err
		}
		in.runOptional("systemctl", "reset-failed", c.Service)
	} else {
		log.Printf("✔ %s not present", unitPath)
	}

	// 2. Binary.
	if exists(c.BinPath) {
		if err := in.remove(c.BinPath); err != nil {
			return err
		}
	} else {
		log.Printf("✔ %s not present", c.BinPath)
	}

	if !purge {
		log.Printf("✅ uninstalled %s; kept %s and user %s (use -purge to remove them)", c.Service, c.WorkDir, c.User)
		return nil
	}

	// 3. Working directory (database, geo data).
	if exists(c.WorkDir) {
		log.Printf("→ rm -rf %s", c.WorkDir)
		if !c.DryRun {
			if err := os.RemoveAll(c.WorkDir); err != nil {
				return err
			}
		}
	} else {
		log.Printf("✔ %s not present", c.WorkDir)
	}

	// 4. User, then group (userdel may already have removed a same-named group).
	if _, err := user.Lookup(c.User); err == nil {
		if err := in.run("userdel", c.User); err != nil {
			return err
		}
	} else {
		log.Printf("✔ user %s not present", c.User)
	}
	if groupExists(c.Group) {
		if err := in.run("groupdel", c.Group); err != nil {
			return err
		}
	} else {
		log.Printf("✔ group %s not present", c.Group)
	}

	log.Printf("✅ uninstalled and purged %s", c.Service)
	return nil
}

// checkSafeToDelete refuses to rm -rf a path that is too short or a
// well-known system directory, in case -workdir was mistyped.
func checkSafeToDelete(dir string) error {
	clean := filepath.Clean(dir)
	parts := strings.Split(strings.Trim(clean, "/"), "/")
	protected := map[string]bool{
		"/": true, "/bin": true, "/boot": true, "/dev": true, "/etc": true, "/home": true,
		"/lib": true, "/lib64": true, "/opt": true, "/proc": true, "/root": true, "/run": true,
		"/sbin": true, "/srv": true, "/sys": true, "/tmp": true, "/usr": true, "/var": true,
		"/var/lib": true, "/var/log": true, "/usr/local": true, "/usr/share": true, "/usr/local/share": true,
	}
	if (clean != dir && clean+"/" != dir) || len(parts) < 2 || protected[clean] {
		return fmt.Errorf("refusing to delete -workdir %q with -purge", dir)
	}
	return nil
}

func groupExists(name string) bool {
	_, err := user.LookupGroup(name)
	return err == nil
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// runOptional runs a command and only logs a failure (e.g. a unit that is
// already stopped or unknown).
func (in *installer) runOptional(name string, args ...string) {
	if err := in.run(name, args...); err != nil {
		log.Printf("  (ignored) %v", err)
	}
}

func (in *installer) remove(path string) error {
	log.Printf("→ rm %s", path)
	if in.dry {
		return nil
	}
	return os.Remove(path)
}
