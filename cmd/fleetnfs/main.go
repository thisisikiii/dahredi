// Copyright (c) 2026 fleetnfs authors
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

// The fleetnfs command exports one local directory read-write over
// NFSv4.1/4.2 on a single TCP port, with no rpcbind, mountd or kernel
// nfsd. Clients mount it with the kernel NFS client:
//
//	mount -t nfs4 -o vers=4.2,port=2049 HOST:/ /mnt
package main

import (
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	nfsv4 "github.com/thisisikiii/fleetnfs"
	"github.com/thisisikiii/fleetnfs/diskfs"
)

var (
	export  = flag.String("export", "", "directory to export (required)")
	listen  = flag.String("listen", ":2049", "TCP address to listen on")
	allow   = flag.String("allow", "127.0.0.0/8,::1/128,100.64.0.0/10,fd7a:115c:a1e0::/48", "comma-separated client networks allowed to connect (default: loopback and Tailscale)")
	ro      = flag.Bool("ro", false, "export read-only")
	squash  = flag.String("squash", "none", "identity mapping: none, root or all")
	anonUID = flag.Uint("anonuid", 65534, "uid for squashed users")
	anonGID = flag.Uint("anongid", 65534, "gid for squashed users")
	state   = flag.String("state", "/var/lib/fleetnfs", "directory for the filehandle key")
	maxIO   = flag.Int("maxio", 1<<20, "maximum READ/WRITE size in bytes")
	lease   = flag.Duration("lease", 0, "lease time (default 90s)")
	maxOpen = flag.Int("maxopen", 4096, "maximum cached open files")
	verbose = flag.Bool("v", false, "log every operation (slow)")
	stats   = flag.Duration("stats", 0, "log operation counters at this interval (0 = off)")
	memMiB  = flag.Int("memlimit", 128, "soft memory limit in MiB (Go GC target)")
	gcPct   = flag.Int("gcpercent", 400, "Go GC percent; the memory limit still caps the heap")
)

func main() {
	flag.Parse()
	if *export == "" {
		log.Fatal("fleetnfs: -export is required")
	}
	nets, err := parseNets(*allow)
	if err != nil {
		log.Fatal(err)
	}
	key, err := loadKey(*state)
	if err != nil {
		log.Fatal(err)
	}
	syscall.Umask(0) // clients send the mode they want
	// Each 1 MiB READ or WRITE allocates; with the default GOGC=100 the
	// small heap triggers a GC every few requests, costing about 40% of
	// cold-read throughput. Collect less often and let the limit cap memory.
	debug.SetGCPercent(*gcPct)
	debug.SetMemoryLimit(int64(*memMiB) << 20)
	// Request buffers (up to -maxio each, one per in-flight call) sit in a
	// pool that only a GC empties. Without allocations no GC runs, so a
	// burst of large writes would keep its memory. Return it periodically.
	go func() {
		for range time.Tick(30 * time.Second) {
			debug.FreeOSMemory()
		}
	}()

	fsys, err := diskfs.New(*export, diskfs.Options{
		Secret:   key,
		Squash:   *squash,
		AnonUID:  uint32(*anonUID),
		AnonGID:  uint32(*anonGID),
		ReadOnly: *ro,
		MaxOpen:  *maxOpen,
	})
	if err != nil {
		log.Fatal(err)
	}
	srv := &nfsv4.Server{
		FS:          fsys,
		MaxIO:       *maxIO,
		LeaseTime:   *lease,
		ServerScope: "fleetnfs",
		// Clients with state can't be kept "courteously" for long once
		// they can hold write locks: expire them after a few leases.
		ClientExpiry: 5 * time.Minute,
	}
	if *verbose {
		srv.Debugf = log.Printf
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("fleetnfs: exporting %s (%s, squash=%s) on %v, clients %s", *export, mode(*ro), *squash, ln.Addr(), *allow)

	if *stats > 0 {
		go func() {
			for range time.Tick(*stats) {
				st := srv.Stats()
				log.Printf("fleetnfs: stats %+v", st)
			}
		}()
	}
	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		<-c
		srv.Close()
	}()
	if err := srv.Serve(&allowListener{Listener: ln, nets: nets}); err != nil && !errors.Is(err, nfsv4.ErrServerClosed) {
		log.Fatal(err)
	}
}

func mode(ro bool) string {
	if ro {
		return "read-only"
	}
	return "read-write"
}

func parseNets(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, fmt.Errorf("fleetnfs: -allow: %w", err)
		}
		out = append(out, p.Masked())
	}
	if len(out) == 0 {
		return nil, errors.New("fleetnfs: -allow is empty")
	}
	return out, nil
}

// loadKey reads the filehandle HMAC key, creating it on first start.
// Losing it makes every client's filehandles stale.
func loadKey(dir string) ([]byte, error) {
	p := filepath.Join(dir, "handle.key")
	b, err := os.ReadFile(p)
	if err == nil {
		if len(b) < 16 {
			return nil, fmt.Errorf("fleetnfs: %s is too short", p)
		}
		return b, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b = make([]byte, 32)
	rand.Read(b)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		return nil, err
	}
	return b, nil
}

// allowListener drops connections from outside the allowed networks.
type allowListener struct {
	net.Listener
	nets []netip.Prefix
}

func (l *allowListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil && allowed(l.nets, ap.Addr().Unmap()) {
			if tc, ok := c.(*net.TCPConn); ok {
				tc.SetNoDelay(true)
			}
			return c, nil
		}
		log.Printf("fleetnfs: refused connection from %v", c.RemoteAddr())
		c.Close()
	}
}

func allowed(nets []netip.Prefix, a netip.Addr) bool {
	for _, p := range nets {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
