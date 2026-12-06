// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

package main

import (
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/thisisikiii/dahredi"
	"github.com/thisisikiii/dahredi/diskfs"
	"github.com/thisisikiii/dahredi/internal/agent"
	"github.com/thisisikiii/dahredi/internal/netx"
	"github.com/thisisikiii/dahredi/internal/version"
)

// runNode serves the export root over NFS (every share is a top-level
// directory, mounted as HOST:/<share>) and runs the agent API the hub
// uses to manage shares and replicas.
func runNode(args []string) {
	fl := flag.NewFlagSet("node", flag.ExitOnError)
	var (
		root    = fl.String("root", "/data/dahredi", "export root; shares are its top-level directories")
		listen  = fl.String("listen", ":2049", "NFS TCP address")
		api     = fl.String("api", ":7049", "agent API address")
		allow   = fl.String("allow", netx.DefaultAllow, "comma-separated client networks allowed to connect")
		ro      = fl.Bool("ro", false, "serve NFS read-only")
		squash  = fl.String("squash", "none", "identity mapping: none, root or all")
		anonUID = fl.Uint("anonuid", 65534, "uid for squashed users")
		anonGID = fl.Uint("anongid", 65534, "gid for squashed users")
		state   = fl.String("state", "/var/lib/dahredi", "directory for the filehandle key and agent token")
		maxIO   = fl.Int("maxio", 1<<20, "maximum READ/WRITE size in bytes")
		lease   = fl.Duration("lease", 0, "lease time (default 90s)")
		maxOpen = fl.Int("maxopen", 4096, "maximum cached open files")
		memMiB  = fl.Int("memlimit", 128, "soft memory limit in MiB")
		verbose = fl.Bool("v", false, "log every NFS operation (slow)")
	)
	fl.Parse(args)

	nets, err := netx.ParseNets(*allow)
	if err != nil {
		log.Fatal(err)
	}
	key, err := netx.LoadSecret(filepath.Join(*state, "handle.key"), 32, false)
	if err != nil {
		log.Fatal(err)
	}
	token, err := netx.LoadSecret(filepath.Join(*state, "agent.token"), 32, true)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*root, 0o755); err != nil {
		log.Fatal(err)
	}
	syscall.Umask(0) // clients send the mode they want
	debug.SetMemoryLimit(int64(*memMiB) << 20)
	// Request buffers sit in a pool only a GC empties; without traffic no
	// GC runs, so return memory after bursts.
	go func() {
		for range time.Tick(30 * time.Second) {
			debug.FreeOSMemory()
		}
	}()

	ag := agent.New(*root, token)
	fsys, err := diskfs.New(*root, diskfs.Options{
		Secret:   key,
		Squash:   *squash,
		AnonUID:  uint32(*anonUID),
		AnonGID:  uint32(*anonGID),
		ReadOnly: *ro,
		MaxOpen:  *maxOpen,
		OnChange: ag.Changed, // the hub syncs replicas soon after writes
	})
	if err != nil {
		log.Fatal(err)
	}
	srv := &dahredi.Server{
		FS:           fsys,
		MaxIO:        *maxIO,
		LeaseTime:    *lease,
		ServerScope:  "dahredi",
		ClientExpiry: 5 * time.Minute,
	}
	if *verbose {
		srv.Debugf = log.Printf
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	aln, err := net.Listen("tcp", *api)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("dahredi %s node: exporting %s on %v (NFS), agent API on %v, clients %s", version.Version, *root, ln.Addr(), aln.Addr(), *allow)

	hs := &http.Server{Handler: ag, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := hs.Serve(&netx.AllowListener{Listener: aln, Nets: nets}); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		<-c
		hs.Close()
		srv.Close()
	}()
	if err := srv.Serve(&netx.AllowListener{Listener: ln, Nets: nets}); err != nil && !errors.Is(err, dahredi.ErrServerClosed) {
		log.Fatal(err)
	}
}
