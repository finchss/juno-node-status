package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/junocash/nodestatus/internal/fastip2c"
)

// defaultGeoMaxAge is how old the geo data files may get before they are
// downloaded again.
const defaultGeoMaxAge = 48 * time.Hour

// updateGeoData downloads the IP-to-country and ASN databases into dir.
// Files younger than maxAge are skipped; maxAge <= 0 downloads them all.
// It returns how many files were downloaded.
func updateGeoData(dir, formatName string, maxAge time.Duration) (int, error) {
	format, err := fastip2c.ParseFormat(formatName)
	if err != nil {
		return 0, err
	}
	ctx := context.Background()
	var updated, failed int
	for _, db := range fastip2c.Databases {
		target := filepath.Join(dir, db.Name+format.Ext())
		if maxAge > 0 {
			if st, err := os.Stat(target); err == nil && time.Since(st.ModTime()) < maxAge {
				log.Printf("✔ %s is up-to-date (modified %s)", target, st.ModTime().Format(time.RFC3339))
				continue
			}
		}
		log.Printf("↓ Downloading %s ...", db.URL)
		var n int
		for attempt := 1; attempt <= 3; attempt++ {
			if attempt > 1 {
				log.Printf("  attempt %d failed: %v", attempt-1, err)
				time.Sleep(2 * time.Second)
			}
			if n, err = fastip2c.Download(ctx, db.URL, target, format); err == nil {
				break
			}
		}
		if err != nil {
			log.Printf("❌ %s: %v", target, err)
			failed++
			continue
		}
		log.Printf("✅ Updated %s (%d bytes)", target, n)
		updated++
	}
	if failed > 0 {
		return updated, fmt.Errorf("%d of %d files failed to update", failed, len(fastip2c.Databases))
	}
	return updated, nil
}
