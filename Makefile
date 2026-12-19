BINARY  := nodestatus
DIST    := dist
LINUX   := $(DIST)/juno-node-status-linux-amd64
GEODIR  := data
GOFLAGS := -trimpath
LDFLAGS := -s -w

.PHONY: all build linux clean distclean disclean

all: build

## build: native binary (./nodestatus)
build:
	go build $(GOFLAGS) -o $(BINARY) .

## linux: static linux/amd64 binary in dist/
linux:
	@mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(LINUX) .

## clean: remove built binaries
clean:
	rm -f $(BINARY)
	rm -rf $(DIST)

## distclean: clean, plus the downloaded ip2c geo data files
distclean: clean
	rm -f $(GEODIR)/asn-ipv4-num.* $(GEODIR)/geo-whois-asn-country-ipv4-num.*
	rmdir $(GEODIR) 2>/dev/null || true

disclean: distclean
