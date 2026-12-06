// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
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

	if _, err := h.createShare(ctx, "data", "a1", []string{"b1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.createShare(ctx, "../x", "a1", nil); err == nil {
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

	// Copy, move and mkdir run on the primary and never overwrite.
	fsop := func(op, from, to string) int {
		req, _ := http.NewRequest("POST", hs.URL+"/api/shares/data/fs", strings.NewReader(fmt.Sprintf(`{"op":%q,"from":%q,"to":%q}`, op, from, to)))
		req.Header.Set("Authorization", "Bearer "+string(h.admin))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, c := range []struct {
		op, from, to string
		code         int
	}{
		{"mkdir", "", "empty/sub", 200},
		{"copy", "dir", "dir2", 200},
		{"copy", "dir", "dir2", 409},
		{"copy", "dir", "dir/inner", 400},
		{"copy", "", "x", 400},
		{"move", "dir2/hello.txt", "moved.txt", 200},
		{"move", "nope", "nope2", 404},
		{"chmod", "dir", "x", 400},
	} {
		if got := fsop(c.op, c.from, c.to); got != c.code {
			t.Fatalf("%s %s %s: got %d, want %d", c.op, c.from, c.to, got, c.code)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(rootA, "data/moved.txt")); string(b) != "hello again" {
		t.Fatalf("moved file has %q", b)
	}
	if _, err := os.Stat(filepath.Join(rootA, "data/dir2/hello.txt")); err == nil {
		t.Fatal("move left the source")
	}
	if fi, err := os.Stat(filepath.Join(rootA, "data/empty/sub")); err != nil || !fi.IsDir() {
		t.Fatalf("mkdir: %v", err)
	}
	if fsop("copy", "../../etc", "x") != 404 || fsop("move", "dir", "../../out") != 200 {
		t.Fatal("paths are not clamped to the share")
	}
	if _, err := os.Stat(filepath.Join(rootA, "data/out/hello.txt")); err != nil {
		t.Fatal("clamped move went elsewhere")
	}
	os.RemoveAll(filepath.Join(rootA, "data/dir2"))
	os.RemoveAll(filepath.Join(rootA, "data/empty"))
	os.Remove(filepath.Join(rootA, "data/moved.txt"))
	os.Rename(filepath.Join(rootA, "data/out"), filepath.Join(rootA, "data/dir"))

	// A replica cannot be the primary, and a second replica gets a first sync.
	if err := h.addReplica(ctx, "data", "a1"); err == nil {
		t.Fatal("primary accepted as replica")
	}
	rootC := startNode(t, h, "c1", "site-c")
	if err := h.addReplica(ctx, "data", "c1"); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if b, _ := os.ReadFile(filepath.Join(rootC, "data/dir/hello.txt")); string(b) == "hello again" {
			break
		}
		if i == 100 {
			t.Fatal("second replica never got the first sync")
		}
		time.Sleep(50 * time.Millisecond)
	}
	for h.shares(func(sh *Share) bool { return sh.Sync.Running }) {
		time.Sleep(20 * time.Millisecond)
	}
	if st, err = h.syncShare(ctx, "data"); err != nil || !st.OK || len(h.st.Shares[0].Syncs) != 2 {
		t.Fatalf("sync to 2 replicas: %+v %v %v", st, err, h.st.Shares[0].Syncs)
	}

	// Promote the second replica: c1 becomes primary, a1 joins the replicas.
	sh, err := h.promote(ctx, "data", "c1")
	if err != nil || sh.Primary != "c1" || strings.Join(sh.Replicas, ",") != "b1,a1" {
		t.Fatalf("promote: %+v %v", sh, err)
	}
	if _, err := h.promote(ctx, "data", "zz"); err == nil {
		t.Fatal("promoted a non-replica")
	}

	// Removing a replica keeps the others.
	if err := h.removeReplica(ctx, "data", "b1"); err != nil || strings.Join(h.st.Shares[0].Replicas, ",") != "a1" {
		t.Fatalf("remove replica: %v %v", err, h.st.Shares[0].Replicas)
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
	for _, r := range []string{rootA, rootC} { // b1 stopped being a replica, so its copy stays
		if _, err := os.Stat(filepath.Join(r, "data")); !os.IsNotExist(err) {
			t.Fatalf("share dir left in %s", r)
		}
	}
}

// shares reports whether any share matches f, under the hub lock.
func (h *Hub) shares(f func(*Share) bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.ContainsFunc(h.st.Shares, f)
}

// A write on the primary syncs the replicas once writes pause, without
// waiting for the schedule; promote waits for a running pass.
func TestSyncOnWrite(t *testing.T) {
	h, err := New(t.TempDir(), "https://example.test", "/bin/true", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	startNode(t, h, "a1", "site-a")
	rootB := startNode(t, h, "b1", "site-b")
	ctx := context.Background()
	if _, err := h.createShare(ctx, "data", "a1", []string{"b1"}); err != nil {
		t.Fatal(err)
	}
	a1 := h.serverLocked("a1")
	put := func(p, body string) {
		q := url.Values{"share": {"data"}, "path": {p}}
		if err := h.call(ctx, a1, "PUT", "/v1/raw", q, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]*watched{}
	h.pollWrites(ctx, seen) // baseline
	put("a.txt", "")
	h.pollWrites(ctx, seen) // write seen: wait for a quiet poll
	if seen["data"].dirty.IsZero() || seen["data"].busy.Load() {
		t.Fatalf("after a write: %+v", seen["data"])
	}
	h.pollWrites(ctx, seen) // quiet: sync
	for i := 0; ; i++ {
		if _, err := os.Stat(filepath.Join(rootB, "data/a.txt")); err == nil && !seen["data"].busy.Load() {
			break
		}
		if i == 100 {
			t.Fatal("replica did not get a.txt after a write")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Promote during a running pass waits for it, then syncs again, so a
	// write made during that pass reaches the new primary.
	h.mu.Lock()
	h.shareLocked("data").Sync.Running = true
	h.mu.Unlock()
	put("late.txt", "")
	go func() {
		time.Sleep(300 * time.Millisecond)
		h.mu.Lock()
		h.shareLocked("data").Sync.Running = false
		h.mu.Unlock()
	}()
	if _, err := h.promote(ctx, "data", "b1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rootB, "data/late.txt")); err != nil {
		t.Fatal("promote skipped the final sync during a running pass:", err)
	}
}
