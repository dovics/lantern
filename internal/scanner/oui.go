package scanner

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"strings"
	"sync"
)

//go:embed data/oui.txt.gz
var ouiGzip []byte

// RandomMACVendor is the vendor label used for locally administered (randomized)
// MAC addresses.
const RandomMACVendor = "随机 MAC"

// OUI is an IEEE OUI / IAB vendor database. The data is a compact text table
// (hex prefix + vendor name) gzipped and embedded in the binary. Lookups are
// lazy-loaded and safe for concurrent use.
type OUI struct {
	once    sync.Once
	entries map[string]string
}

// DefaultOUI is the shared embedded vendor table.
var DefaultOUI = &OUI{}

// NewOUIFromReader builds an OUI table from a "PREFIX Vendor" text stream.
// Exposed for tests and custom data files.
func NewOUIFromReader(r io.Reader) (*OUI, error) {
	entries := make(map[string]string, 43000)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		prefix, vendor, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		prefix = strings.ToUpper(strings.TrimSpace(prefix))
		vendor = strings.TrimSpace(vendor)
		if len(prefix) != 6 && len(prefix) != 9 {
			continue
		}
		entries[prefix] = vendor
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	o := &OUI{}
	o.once.Do(func() { o.entries = entries })
	return o, nil
}

func (o *OUI) load() {
	o.once.Do(func() {
		o.entries = map[string]string{}
		zr, err := gzip.NewReader(bytes.NewReader(ouiGzip))
		if err != nil {
			return
		}
		defer zr.Close()
		parsed, err := parseOUILines(zr)
		if err == nil {
			o.entries = parsed
		}
	})
}

func parseOUILines(r io.Reader) (map[string]string, error) {
	entries := make(map[string]string, 43000)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		prefix, vendor, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		entries[strings.ToUpper(prefix)] = strings.TrimSpace(vendor)
	}
	return entries, sc.Err()
}

// Lookup returns the vendor name for a MAC address. Locally administered
// (randomized) MACs return RandomMACVendor. Unknown OUIs return "".
func (o *OUI) Lookup(mac string) string {
	norm, err := NormalizeMAC(mac)
	if err != nil || norm == "" {
		return ""
	}
	if IsLocallyAdministered(norm) {
		return RandomMACVendor
	}
	o.load()
	hex := strings.ToUpper(strings.NewReplacer(":", "", "-", "").Replace(norm))
	// Prefer the longer MA-S (36-bit) assignment when present.
	if len(hex) >= 9 {
		if v, ok := o.entries[hex[:9]]; ok {
			return v
		}
	}
	if v, ok := o.entries[hex[:6]]; ok {
		return v
	}
	return ""
}

// LookupVendor is a convenience wrapper around DefaultOUI.
func LookupVendor(mac string) string { return DefaultOUI.Lookup(mac) }

// OUIEntryCount reports the number of prefixes in the table (loads the data).
func (o *OUI) OUIEntryCount() int {
	o.load()
	return len(o.entries)
}
