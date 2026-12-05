// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

// Package netx has the small network and secret helpers shared by the
// node and the hub.
package netx

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
)

// DefaultAllow is loopback plus the Tailscale address ranges.
const DefaultAllow = "127.0.0.0/8,::1/128,100.64.0.0/10,fd7a:115c:a1e0::/48"

// ParseNets parses a comma-separated list of CIDR prefixes.
func ParseNets(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, fmt.Errorf("allow list: %w", err)
		}
		out = append(out, p.Masked())
	}
	if len(out) == 0 {
		return nil, errors.New("allow list is empty")
	}
	return out, nil
}

// AllowListener drops connections from outside the allowed networks.
type AllowListener struct {
	net.Listener
	Nets []netip.Prefix
}

func (l *AllowListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil && Allowed(l.Nets, ap.Addr().Unmap()) {
			if tc, ok := c.(*net.TCPConn); ok {
				tc.SetNoDelay(true)
			}
			return c, nil
		}
		log.Printf("dahredi: refused connection from %v", c.RemoteAddr())
		c.Close()
	}
}

// Allowed reports whether a is in one of nets.
func Allowed(nets []netip.Prefix, a netip.Addr) bool {
	for _, p := range nets {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// LoadSecret reads a secret file, creating it with n random bytes (hex
// encoded if text is set) on first use.
func LoadSecret(path string, n int, text bool) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		b = []byte(strings.TrimSpace(string(b)))
		if len(b) < 16 {
			return nil, fmt.Errorf("%s is too short", path)
		}
		return b, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	b = make([]byte, n)
	rand.Read(b)
	if text {
		b = []byte(hex.EncodeToString(b))
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return nil, err
	}
	return b, nil
}

// NewToken returns a random 32-byte hex token.
func NewToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// BearerOK checks the request's bearer token in constant time.
func BearerOK(r *http.Request, token []byte) bool {
	h := r.Header.Get("Authorization")
	got, ok := strings.CutPrefix(h, "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(got), token) == 1
}
