// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

// Package agent is the node's management API: shares, files and replica
// sync. The hub is its only intended client. Every call needs the node's
// bearer token, and the listener only accepts allowed networks.
//
// All file access goes through os.Root, so a path can never leave its
// share, even through symlinks.
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/thisisikiii/dahredi/internal/netx"
	"github.com/thisisikiii/dahredi/internal/version"
)

// ShareName is the allowed form of a share name.
var ShareName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// Agent serves the node API.
type Agent struct {
	root  string
	token []byte
	start time.Time
	mux   *http.ServeMux

	mu      sync.Mutex
	syncing map[string]bool
	changes map[string]uint64 // writes per share since start, from NFS and this API
}

// New returns an agent for the export root.
func New(root string, token []byte) *Agent {
	a := &Agent{root: root, token: token, start: time.Now(), syncing: map[string]bool{}, changes: map[string]uint64{}}
	m := http.NewServeMux()
	m.HandleFunc("GET /v1/health", a.health)
	m.HandleFunc("GET /v1/shares", a.listShares)
	m.HandleFunc("POST /v1/shares", a.createShare)
	m.HandleFunc("DELETE /v1/shares/{name}", a.deleteShare)
	m.HandleFunc("GET /v1/ls", a.ls)
	m.HandleFunc("GET /v1/raw", a.readFile)
	m.HandleFunc("PUT /v1/raw", a.writeFile)
	m.HandleFunc("DELETE /v1/raw", a.removeFile)
	m.HandleFunc("POST /v1/fsop", a.fsop)
	m.HandleFunc("GET /v1/manifest", a.manifest)
	m.HandleFunc("POST /v1/sync", a.sync)
	m.HandleFunc("GET /v1/changes", a.listChanges)
	a.mux = m
	return a
}

// Changed counts a write to share. The NFS server calls it for every
// change, so it must stay cheap.
func (a *Agent) Changed(share string) {
	a.mu.Lock()
	a.changes[share]++
	a.mu.Unlock()
}

// Changes is the answer of GET /v1/changes: a write counter per share. The
// counters restart from zero when the node starts; Start tells restarts
// apart.
type Changes struct {
	Start  int64             `json:"start"`
	Shares map[string]uint64 `json:"shares"`
}

func (a *Agent) listChanges(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	c := Changes{Start: a.start.UnixNano(), Shares: make(map[string]uint64, len(a.changes))}
	for k, v := range a.changes {
		c.Shares[k] = v
	}
	a.mu.Unlock()
	writeJSON(w, c)
}

func (a *Agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !netx.BearerOK(r, a.token) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	a.mux.ServeHTTP(w, r)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func httpErr(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, fs.ErrNotExist):
		code = http.StatusNotFound
	case errors.Is(err, fs.ErrExist):
		code = http.StatusConflict
	case errors.Is(err, errBadRequest), errors.Is(err, fs.ErrInvalid):
		code = http.StatusBadRequest
	}
	http.Error(w, err.Error(), code)
}

var errBadRequest = errors.New("bad request")

// openShare opens the named share as an os.Root.
func (a *Agent) openShare(name string) (*os.Root, error) {
	if !ShareName.MatchString(name) {
		return nil, fmt.Errorf("%w: bad share name %q", errBadRequest, name)
	}
	return os.OpenRoot(path.Join(a.root, name))
}

// relPath cleans a client path into a path relative to the share root.
func relPath(p string) string {
	p = path.Clean("/" + p)
	if p == "/" {
		return "."
	}
	return p[1:]
}

func (a *Agent) health(w http.ResponseWriter, r *http.Request) {
	var s syscall.Statfs_t
	syscall.Statfs(a.root, &s)
	ents, _ := os.ReadDir(a.root)
	n := 0
	for _, e := range ents {
		if e.IsDir() && ShareName.MatchString(e.Name()) {
			n++
		}
	}
	writeJSON(w, map[string]any{
		"version":   version.Version,
		"root":      a.root,
		"total":     s.Blocks * uint64(s.Bsize),
		"avail":     s.Bavail * uint64(s.Bsize),
		"shares":    n,
		"uptimeSec": int(time.Since(a.start).Seconds()),
	})
}

// ShareInfo describes a share on a node.
type ShareInfo struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
}

func (a *Agent) listShares(w http.ResponseWriter, r *http.Request) {
	ents, err := os.ReadDir(a.root)
	if err != nil {
		httpErr(w, err)
		return
	}
	out := []ShareInfo{}
	for _, e := range ents {
		if !e.IsDir() || !ShareName.MatchString(e.Name()) {
			continue
		}
		si := ShareInfo{Name: e.Name()}
		// shortcut: walks the whole share on every call; cache it if
		// shares grow to millions of files.
		if rt, err := a.openShare(e.Name()); err == nil {
			fs.WalkDir(rt.FS(), ".", func(p string, d fs.DirEntry, err error) error {
				if err == nil && d.Type().IsRegular() {
					if info, err := d.Info(); err == nil {
						si.Bytes += info.Size()
						si.Files++
					}
				}
				return nil
			})
			rt.Close()
		}
		out = append(out, si)
	}
	writeJSON(w, out)
}

func (a *Agent) createShare(w http.ResponseWriter, r *http.Request) {
	var req struct{ Name string }
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !ShareName.MatchString(req.Name) {
		httpErr(w, fmt.Errorf("%w: bad share name", errBadRequest))
		return
	}
	p := path.Join(a.root, req.Name)
	if err := os.Mkdir(p, 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
		httpErr(w, err)
		return
	}
	// Apps in containers run as many different users; shares start open
	// to all, like a fresh volume. Tighten with chmod from a client.
	os.Chmod(p, 0o777)
	writeJSON(w, map[string]string{"name": req.Name})
}

func (a *Agent) deleteShare(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !ShareName.MatchString(name) {
		httpErr(w, fmt.Errorf("%w: bad share name", errBadRequest))
		return
	}
	if err := os.RemoveAll(path.Join(a.root, name)); err != nil {
		httpErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Entry is one directory entry.
type Entry struct {
	Name  string `json:"name"`
	Type  string `json:"type"` // file, dir, link, other
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"` // unix seconds
	Mode  string `json:"mode"`
}

func typeOf(m fs.FileMode) string {
	switch {
	case m.IsDir():
		return "dir"
	case m.IsRegular():
		return "file"
	case m&fs.ModeSymlink != 0:
		return "link"
	}
	return "other"
}

func (a *Agent) ls(w http.ResponseWriter, r *http.Request) {
	rt, err := a.openShare(r.URL.Query().Get("share"))
	if err != nil {
		httpErr(w, err)
		return
	}
	defer rt.Close()
	ents, err := fs.ReadDir(rt.FS(), relPath(r.URL.Query().Get("path")))
	if err != nil {
		httpErr(w, err)
		return
	}
	out := []Entry{}
	for _, e := range ents {
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, Entry{e.Name(), typeOf(info.Mode()), info.Size(), info.ModTime().Unix(), fmt.Sprintf("%04o", info.Mode().Perm())})
	}
	writeJSON(w, out)
}

func (a *Agent) readFile(w http.ResponseWriter, r *http.Request) {
	rt, err := a.openShare(r.URL.Query().Get("share"))
	if err != nil {
		httpErr(w, err)
		return
	}
	defer rt.Close()
	f, err := rt.Open(relPath(r.URL.Query().Get("path")))
	if err != nil {
		httpErr(w, err)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		httpErr(w, fmt.Errorf("%w: not a regular file", errBadRequest))
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	io.Copy(w, f)
}

// writeFile writes the request body to a file, creating parent
// directories. Without append, it writes a temporary file and renames it
// into place, so readers never see a half-written file.
func (a *Agent) writeFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rt, err := a.openShare(q.Get("share"))
	if err != nil {
		httpErr(w, err)
		return
	}
	defer rt.Close()
	p := relPath(q.Get("path"))
	if p == "." {
		httpErr(w, fmt.Errorf("%w: path is the share root", errBadRequest))
		return
	}
	if dir := path.Dir(p); dir != "." {
		if err := rt.MkdirAll(dir, 0o777); err != nil {
			httpErr(w, err)
			return
		}
	}
	mode := fs.FileMode(0o666)
	if m, err := strconv.ParseUint(q.Get("mode"), 8, 32); err == nil {
		mode = fs.FileMode(m) & fs.ModePerm
	}
	var n int64
	if q.Get("append") == "1" {
		f, err := rt.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, mode)
		if err != nil {
			httpErr(w, err)
			return
		}
		n, err = io.Copy(f, r.Body)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			httpErr(w, err)
			return
		}
	} else {
		tmp := path.Join(path.Dir(p), "."+path.Base(p)+".dahredi-tmp")
		f, err := rt.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
		if err != nil {
			httpErr(w, err)
			return
		}
		n, err = io.Copy(f, r.Body)
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = rt.Chmod(tmp, mode)
		}
		if err == nil {
			err = rt.Rename(tmp, p)
		}
		if err != nil {
			rt.Remove(tmp)
			httpErr(w, err)
			return
		}
	}
	a.Changed(q.Get("share"))
	writeJSON(w, map[string]any{"path": p, "bytes": n})
}

func (a *Agent) removeFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rt, err := a.openShare(q.Get("share"))
	if err != nil {
		httpErr(w, err)
		return
	}
	defer rt.Close()
	p := relPath(q.Get("path"))
	if p == "." {
		httpErr(w, fmt.Errorf("%w: use the share delete to remove a share", errBadRequest))
		return
	}
	if q.Get("recursive") == "1" {
		err = rt.RemoveAll(p)
	} else {
		err = rt.Remove(p)
	}
	if err != nil {
		httpErr(w, err)
		return
	}
	a.Changed(q.Get("share"))
	w.WriteHeader(http.StatusNoContent)
}

// MEntry is one manifest entry, used for replication.
type MEntry struct {
	Path  string `json:"p"`
	Type  string `json:"t"` // f, d, l
	Size  int64  `json:"s,omitempty"`
	MTime int64  `json:"m"` // unix nanoseconds
	Mode  uint32 `json:"o"` // permission bits incl. setuid/setgid/sticky
	UID   uint32 `json:"u"`
	GID   uint32 `json:"g"`
	Link  string `json:"l,omitempty"`
}

func unixMode(m fs.FileMode) uint32 {
	u := uint32(m.Perm())
	if m&fs.ModeSetuid != 0 {
		u |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		u |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		u |= 0o1000
	}
	return u
}

// buildManifest lists every file, directory and symlink in a share,
// sorted so parents come before children. Other types (sockets, FIFOs,
// devices) and Dahredi temp files are skipped.
func buildManifest(rt *os.Root) ([]MEntry, error) {
	var out []MEntry
	err := fs.WalkDir(rt.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == "." {
				return err
			}
			return nil // vanished meanwhile
		}
		if p == "." || strings.HasSuffix(p, ".dahredi-tmp") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		e := MEntry{Path: p, MTime: info.ModTime().UnixNano(), Mode: unixMode(info.Mode())}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			e.UID, e.GID = st.Uid, st.Gid
		}
		switch typeOf(info.Mode()) {
		case "dir":
			e.Type = "d"
		case "file":
			e.Type, e.Size = "f", info.Size()
		case "link":
			e.Type = "l"
			if e.Link, err = rt.Readlink(p); err != nil {
				return nil
			}
		default:
			return nil
		}
		out = append(out, e)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

func (a *Agent) manifest(w http.ResponseWriter, r *http.Request) {
	rt, err := a.openShare(r.URL.Query().Get("share"))
	if err != nil {
		httpErr(w, err)
		return
	}
	defer rt.Close()
	m, err := buildManifest(rt)
	if err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, m)
}
