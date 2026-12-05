// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

// The dahredi command runs either a storage node or the hub.
//
//	dahredi node   NFSv4.1/4.2 server plus the node agent API
//	dahredi hub    control plane: share menu, replicas, web UI, MCP
package main

import (
	"fmt"
	"os"

	"github.com/thisisikiii/dahredi/internal/hub"
	"github.com/thisisikiii/dahredi/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "node":
		runNode(args)
	case "hub":
		hub.Main(args)
	case "version", "-v", "--version":
		fmt.Println("dahredi", version.Version)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `dahredi %s

usage:
  dahredi node [flags]   run a storage node (NFS + agent API)
  dahredi hub [flags]    run the hub (web UI, API, MCP, replication)
  dahredi version

Run "dahredi node -h" or "dahredi hub -h" for flags.
`, version.Version)
	os.Exit(2)
}
