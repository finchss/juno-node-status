package fastip2c

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Download URLs (ip-location-db via jsDelivr). See
// https://github.com/sapics/ip-location-db for licensing and refresh cadence.
const (
	CountryDbURL = "https://cdn.jsdelivr.net/npm/@ip-location-db/geo-whois-asn-country/geo-whois-asn-country-ipv4-num.csv"
	AsnDbURL     = "https://cdn.jsdelivr.net/npm/@ip-location-db/asn/asn-ipv4-num.csv"
)

// Databases lists the files to download: base name and URL.
var Databases = []struct{ Name, URL string }{
	{CountryDbName, CountryDbURL},
	{AsnDbName, AsnDbURL},
}

// DbFormat selects how downloaded files are stored.
type DbFormat int

const (
	FormatZstd DbFormat = iota // <name>.csv.zst (~5-7 MB for both)
	FormatCSV                  // <name>.csv (~30 MB for both)
)

// ParseFormat accepts "zst"/"zstd" or "csv".
func ParseFormat(s string) (DbFormat, error) {
	switch strings.ToLower(s) {
	case "zst", "zstd":
		return FormatZstd, nil
	case "csv":
		return FormatCSV, nil
	}
	return 0, fmt.Errorf("unknown geo format %q (want zst or csv)", s)
}

// Ext returns the file extension for the format.
func (f DbFormat) Ext() string {
	if f == FormatCSV {
		return ".csv"
	}
	return ".csv.zst"
}

// Download fetches url and stores it in path in the given format. The file is
// written to a temporary name and renamed into place, so an interrupted or
// bad download never replaces a good file. It returns the bytes written.
func Download(ctx context.Context, url, path string, format DbFormat) (int, error) {
	data, err := fetch(ctx, url)
	if err != nil {
		return 0, err
	}
	if err := checkCSV(data); err != nil {
		return 0, fmt.Errorf("%s: %w", url, err)
	}
	if format == FormatZstd {
		enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBestCompression))
		if err != nil {
			return 0, err
		}
		data = enc.EncodeAll(data, nil)
		enc.Close()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}
	return len(data), writeAtomic(path, data)
}

func fetch(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 512<<20))
}

// checkCSV rejects an error page or truncated body served in place of the data.
func checkCSV(data []byte) error {
	first, _, _ := strings.Cut(string(data[:min(len(data), 256)]), "\n")
	if len(data) < 1<<20 || first == "" || first[0] < '0' || first[0] > '9' || strings.Count(first, ",") < 2 {
		return errors.New("response does not look like a range database")
	}
	return nil
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
