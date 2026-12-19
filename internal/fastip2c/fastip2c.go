// Package fastip2c is an in-memory IPv4 → country / ASN lookup over the
// ip-location-db range databases (https://github.com/sapics/ip-location-db).
//
// It reads plain, zstd- or gzip-compressed CSV files.
package fastip2c

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/klauspost/compress/zstd"
)

// Debug enables logging of the database search.
var Debug = false

const (
	CountryDbName = "geo-whois-asn-country-ipv4-num"
	AsnDbName     = "asn-ipv4-num"
)

// Extensions tried in each search directory, in order.
var extensions = []string{".csv.zstd", ".zstd", ".csv.zst", ".zst", ".csv"}

type countryItem struct {
	start, end uint32
	country    uint16 // index into FastIp2C.countries
}

type asnItem struct {
	start, end uint32
	asn        uint32
	network    int // index into FastIp2C.networks
}

// FastIp2C holds the loaded databases.
type FastIp2C struct {
	countryItems []countryItem
	asnItems     []asnItem
	countries    []string
	networks     []string

	loadedCountriesFrom string
	loadedAsnFrom       string
}

// SearchDirs returns the directories NewReallyEasy searches, in order.
func SearchDirs() []string {
	dirs := []string{".", "./data", ".fastip2c"}
	if home := os.Getenv("HOME"); home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".local/share/fastip2c"),
			filepath.Join(home, ".local/fastip2c"),
			filepath.Join(home, ".share/fastip2c"),
			filepath.Join(home, ".fastip2c"),
		)
	}
	return append(dirs, "/usr/share", "/usr/local/share")
}

// NewReallyEasy loads the first directory in SearchDirs that holds both
// databases with the same extension.
func NewReallyEasy() (*FastIp2C, error) {
	dirs := SearchDirs()
	for _, d := range dirs {
		debugf("Looking for databases in %q", d)
		for _, ext := range extensions {
			countryPath := filepath.Join(d, CountryDbName+ext)
			asnPath := filepath.Join(d, AsnDbName+ext)
			if !exists(countryPath) || !exists(asnPath) {
				continue
			}
			f, err := Load(countryPath, asnPath)
			if err != nil {
				debugf("Skipping %s: %v", d, err)
				continue
			}
			debugf("Loaded %d country ranges from %q", len(f.countryItems), countryPath)
			debugf("Loaded %d ASN ranges from %q", len(f.asnItems), asnPath)
			return f, nil
		}
	}
	return nil, fmt.Errorf("couldn't find geo databases, searched in %v; run with -update-geo to download them", dirs)
}

// Load reads both databases from the given paths.
func Load(countryPath, asnPath string) (*FastIp2C, error) {
	f := &FastIp2C{}
	if err := f.loadCountries(countryPath); err != nil {
		return nil, fmt.Errorf("%s: %w", countryPath, err)
	}
	if err := f.loadAsns(asnPath); err != nil {
		return nil, fmt.Errorf("%s: %w", asnPath, err)
	}
	if len(f.countryItems) == 0 || len(f.asnItems) == 0 {
		return nil, errors.New("database is empty")
	}
	return f, nil
}

func (f *FastIp2C) GetNumCountryItems() int { return len(f.countryItems) }
func (f *FastIp2C) GetNumAsnItems() int     { return len(f.asnItems) }
func (f *FastIp2C) LoadedCountryDb() string { return f.loadedCountriesFrom }
func (f *FastIp2C) LoadedAsnDb() string     { return f.loadedAsnFrom }

// GetAll returns country code, ASN and network name for ip. Unknown values
// are "XX" (country, ASN) and "" (network).
func (f *FastIp2C) GetAll(ip string) (country, asn, network string) {
	country = f.GetCountry(ip)
	asn, network = f.GetAsn(ip)
	return
}

// GetCountry returns the two-letter country code for ip, or "XX".
func (f *FastIp2C) GetCountry(ip string) string {
	n, ok := ipv4ToUint(ip)
	if !ok || n == 0 || isPrivate(n) {
		return "XX"
	}
	items := f.countryItems
	i := sort.Search(len(items), func(i int) bool { return items[i].end >= n })
	if i < len(items) && items[i].start <= n {
		return f.countries[items[i].country]
	}
	return "XX"
}

// GetAsn returns the ASN (as a decimal string, or "XX") and network name for ip.
func (f *FastIp2C) GetAsn(ip string) (asn, network string) {
	n, ok := ipv4ToUint(ip)
	if !ok || n == 0 {
		return "XX", ""
	}
	items := f.asnItems
	i := sort.Search(len(items), func(i int) bool { return items[i].end >= n })
	if i < len(items) && items[i].start <= n {
		return strconv.FormatUint(uint64(items[i].asn), 10), f.networks[items[i].network]
	}
	return "XX", ""
}

func (f *FastIp2C) loadCountries(path string) error {
	index := map[string]uint16{}
	err := readRanges(path, 3, func(start, end uint32, rec []string) {
		idx, ok := index[rec[2]]
		if !ok {
			idx = uint16(len(f.countries))
			index[rec[2]] = idx
			f.countries = append(f.countries, rec[2])
		}
		f.countryItems = append(f.countryItems, countryItem{start, end, idx})
	})
	if err != nil {
		return err
	}
	sort.Slice(f.countryItems, func(i, j int) bool { return f.countryItems[i].start < f.countryItems[j].start })
	f.loadedCountriesFrom = path
	return nil
}

func (f *FastIp2C) loadAsns(path string) error {
	index := map[string]int{}
	err := readRanges(path, 4, func(start, end uint32, rec []string) {
		asn, err := strconv.ParseUint(rec[2], 10, 32)
		if err != nil {
			return
		}
		idx, ok := index[rec[3]]
		if !ok {
			idx = len(f.networks)
			index[rec[3]] = idx
			f.networks = append(f.networks, rec[3])
		}
		f.asnItems = append(f.asnItems, asnItem{start, end, uint32(asn), idx})
	})
	if err != nil {
		return err
	}
	sort.Slice(f.asnItems, func(i, j int) bool { return f.asnItems[i].start < f.asnItems[j].start })
	f.loadedAsnFrom = path
	return nil
}

// readRanges parses "start,end,..." records, skipping rows whose start/end
// are not decimal IPv4 numbers (e.g. IPv6 rows or headers).
func readRanges(path string, minFields int, add func(start, end uint32, rec []string)) error {
	data, err := readMaybeCompressed(path)
	if err != nil {
		return err
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	r.ReuseRecord = true
	for {
		rec, err := r.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if len(rec) < minFields {
			return fmt.Errorf("invalid record %v: expected at least %d fields", rec, minFields)
		}
		start, err1 := strconv.ParseUint(rec[0], 10, 32)
		end, err2 := strconv.ParseUint(rec[1], 10, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		add(uint32(start), uint32(end), rec)
	}
}

// readMaybeCompressed reads a file, decompressing zstd or gzip based on its
// magic bytes rather than its name.
func readMaybeCompressed(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	switch {
	case bytes.HasPrefix(data, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		dec, err := zstd.NewReader(nil)
		if err != nil {
			return nil, err
		}
		defer dec.Close()
		return dec.DecodeAll(data, nil)
	case bytes.HasPrefix(data, []byte{0x1f, 0x8b}):
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return io.ReadAll(zr)
	}
	return data, nil
}

func ipv4ToUint(ip string) (uint32, bool) {
	addr := net.ParseIP(ip)
	if addr == nil {
		return 0, false
	}
	v4 := addr.To4()
	if v4 == nil {
		return 0, false
	}
	return binary.BigEndian.Uint32(v4), true
}

// isPrivate reports 192.168/16, 127/8 and 172.16/12.
func isPrivate(n uint32) bool {
	return (n >= 3232235520 && n <= 3232301055) ||
		(n >= 2130706432 && n <= 2147483647) ||
		(n >= 2886729728 && n <= 2887778303)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

var logger = log.New(os.Stderr, "fastip2c: ", log.LstdFlags)

func debugf(format string, args ...any) {
	if Debug {
		logger.Printf(format, args...)
	}
}
