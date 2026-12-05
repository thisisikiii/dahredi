// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thisisikiii/dahredi/internal/agent"
)

// startNode runs an agent on a temp root and registers it with the hub.
func startNode(t *testing.T, h *Hub, name, site string) string {
	root := t.TempDir()
	tok := "tok-" + name
	ts := httptest.NewServer(agent.New(root, []byte(tok)))
	t.Cleanup(ts.Close)
	u, _ := url.Parse(ts.URL)
	port, _ := strconv.Atoi(u.Port())
	h.st.Servers = append(h.st.Servers, &Server{Name: name, Site: site, Addr: u.Hostname(), NFSPort: 2049, APIPort: port, Token: tok})
	return root
}

func TestShareLifecycle(t *testing.T) {
	h, err := New(t.TempDir(), "https://example.test", "/bin/true", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	rootA := startNode(t, h, "a1", "site-a")
	rootB := startNode(t, h, "b1", "site-b")
	ctx := context.Background()
	hs := httptest.NewServer(h.Handler())
	defer hs.Close()

	// The console must never be served stale from a cache.
	for _, p := range []string{"/", "/app.js"} {
		resp, err := http.Get(hs.URL + p)
		if err != nil || resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-cache" {
			t.Fatalf("GET %s: %v %v %q", p, err, resp.Status, resp.Header.Get("Cache-Control"))
		}
		resp.Body.Close()
	}

	if _, err := h.createShare(ctx, "data", "a1", "b1"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.createShare(ctx, "../x", "a1", ""); err == nil {
		t.Fatal("bad share name accepted")
	}

	// Write through the hub API, as the UI does.
	put := func(path, body string) *http.Response {
		req, _ := http.NewRequest("PUT", hs.URL+"/api/shares/data/file?path="+url.QueryEscape(path), strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+string(h.admin))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if r := put("dir/hello.txt", "hello"); r.StatusCode/100 != 2 {
		t.Fatalf("put: %s", r.Status)
	}
	// "../" is clamped at the share root, never above it.
	put("../../escape.txt", "x")
	if _, err := os.Stat(filepath.Join(rootA, "escape.txt")); err == nil {
		t.Fatal("write escaped the share")
	}
	os.Remove(filepath.Join(rootA, "data/escape.txt"))
	req, _ := http.NewRequest("GET", hs.URL+"/api/shares", nil)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 {
		t.Fatalf("no token: got %s, want 401", resp.Status)
	}

	// Sync to the replica, then change and delete on the primary and sync again.
	st, err := h.syncShare(ctx, "data")
	if err != nil || !st.OK || st.Result.Copied != 1 {
		t.Fatalf("sync 1: %+v %v", st, err)
	}
	if b, _ := os.ReadFile(filepath.Join(rootB, "data/dir/hello.txt")); string(b) != "hello" {
		t.Fatalf("replica has %q", b)
	}
	os.WriteFile(filepath.Join(rootA, "data/dir/hello.txt"), []byte("hello again"), 0o644)
	os.WriteFile(filepath.Join(rootB, "data/stray"), []byte("x"), 0o644)
	if st, err = h.syncShare(ctx, "data"); err != nil || !st.OK || st.Result.Copied != 1 || st.Result.Deleted != 1 {
		t.Fatalf("sync 2: %+v %v", st.Result, err)
	}
	if b, _ := os.ReadFile(filepath.Join(rootB, "data/dir/hello.txt")); string(b) != "hello again" {
		t.Fatalf("replica has %q after change", b)
	}

	// Promote: b1 becomes primary.
	sh, err := h.promote(ctx, "data")
	if err != nil || sh.Primary != "b1" || sh.Replica != "a1" {
		t.Fatalf("promote: %+v %v", sh, err)
	}

	// MCP: list tools and read the file from the new primary.
	mcp := func(body string) map[string]any {
		resp, err := http.Post(hs.URL+"/mcp/"+string(h.admin), "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		json.NewDecoder(resp.Body).Decode(&m)
		return m
	}
	if m := mcp(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); len(m["result"].(map[string]any)["tools"].([]any)) != len(tools) {
		t.Fatalf("tools/list: %v", m)
	}
	m := mcp(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read_file","arguments":{"share":"data","path":"dir/hello.txt"}}}`)
	if got := m["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]; got != "hello again" {
		t.Fatalf("read_file: %v", m)
	}

	if err := h.deleteShare(ctx, "data"); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{rootA, rootB} {
		if _, err := os.Stat(filepath.Join(r, "data")); !os.IsNotExist(err) {
			t.Fatalf("share dir left in %s", r)
		}
	}
}
