// Copyright (c) Tailscale Inc & AUTHORS
// SPDX-License-Identifier: BSD-3-Clause

// Package testfs is a simple in-memory dahredi.FS using raw filehandles (the
// 8-byte inode number), for tests.
package testfs

import (
	"encoding/binary"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thisisikiii/dahredi"
)

// FS is an in-memory filesystem.
type FS struct {
	mu    sync.Mutex
	nodes map[uint64]*node
	next  uint64

	// Gen, if non-zero, is included in all filehandles except the
	// root's, and filehandles with a different Gen are stale. Setting
	// it differently in two FS instances simulates a server whose
	// filehandles don't survive restarts.
	Gen uint64

	// StaleHits counts uses of stale filehandles.
	StaleHits atomic.Int64

	// DelegatePolicy, if non-nil, decides delegations.
	DelegatePolicy func(path string, a *dahredi.Attrs) dahredi.Delegation
}

type node struct {
	ino      uint64
	parent   uint64
	path     string
	attrs    dahredi.Attrs
	data     []byte
	target   string
	children map[string]uint64
}

var modTime = time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)

// New returns an empty FS (with just a root directory).
func New() *FS {
	fs := &FS{nodes: make(map[uint64]*node), next: 1}
	fs.nodes[1] = &node{
		ino:      1,
		parent:   1,
		path:     "/",
		attrs:    dahredi.Attrs{Type: dahredi.TypeDir, Mode: 0o755, FileID: 1, Change: 1, ModTime: modTime, Size: 4096},
		children: map[string]uint64{},
	}
	return fs
}

func (fs *FS) mkdirAllLocked(p string) *node {
	n := fs.nodes[1]
	if p == "/" || p == "" {
		return n
	}
	for _, el := range strings.Split(strings.Trim(p, "/"), "/") {
		ino, ok := n.children[el]
		if !ok {
			fs.next++
			ino = fs.next
			fs.nodes[ino] = &node{
				ino:      ino,
				parent:   n.ino,
				path:     path.Join(n.path, el),
				attrs:    dahredi.Attrs{Type: dahredi.TypeDir, Mode: 0o755, FileID: ino, Change: 1, ModTime: modTime, Size: 4096},
				children: map[string]uint64{},
			}
			n.children[el] = ino
			n.attrs.Change++
		}
		n = fs.nodes[ino]
	}
	return n
}

// MkdirAll creates directory p and its parents.
func (fs *FS) MkdirAll(p string) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.mkdirAllLocked(p)
}

func (fs *FS) addLocked(p string, a dahredi.Attrs) *node {
	dir := fs.mkdirAllLocked(path.Dir(p))
	name := path.Base(p)
	if ino, ok := dir.children[name]; ok {
		n := fs.nodes[ino]
		a.FileID = n.ino
		a.Change = n.attrs.Change + 1
		n.attrs = a
		return n
	}
	fs.next++
	a.FileID = fs.next
	a.Change = 1
	n := &node{ino: fs.next, parent: dir.ino, path: p, attrs: a}
	fs.nodes[n.ino] = n
	dir.children[name] = n.ino
	dir.attrs.Change++
	return n
}

// WriteFile creates or replaces the regular file p.
func (fs *FS) WriteFile(p string, data []byte, mode uint32) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	n := fs.addLocked(p, dahredi.Attrs{Type: dahredi.TypeReg, Mode: mode, Size: uint64(len(data)), ModTime: modTime, NumLinks: 1})
	n.data = append([]byte(nil), data...)
}

// Symlink creates the symlink p pointing to target.
func (fs *FS) Symlink(target, p string) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	n := fs.addLocked(p, dahredi.Attrs{Type: dahredi.TypeSymlink, Mode: 0o777, Size: uint64(len(target)), ModTime: modTime})
	n.target = target
}

// Handle returns the filehandle of p, or nil.
func (fs *FS) Handle(p string) dahredi.FileHandle {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	n := fs.nodes[1]
	for _, el := range strings.Split(strings.Trim(p, "/"), "/") {
		if el == "" {
			continue
		}
		ino, ok := n.children[el]
		if !ok {
			return nil
		}
		n = fs.nodes[ino]
	}
	return fs.fh(n.ino)
}

func (fs *FS) fh(ino uint64) dahredi.FileHandle {
	var h dahredi.FileHandle
	if fs.Gen != 0 && ino != 1 {
		h = binary.BigEndian.AppendUint64(h, fs.Gen)
	}
	return binary.BigEndian.AppendUint64(h, ino)
}

func (fs *FS) nodeLocked(h dahredi.FileHandle) (*node, error) {
	var ino uint64
	switch {
	case len(h) == 8:
		ino = binary.BigEndian.Uint64(h)
		if fs.Gen != 0 && ino != 1 {
			fs.StaleHits.Add(1)
			return nil, dahredi.ErrStale
		}
	case len(h) == 16 && fs.Gen != 0:
		if binary.BigEndian.Uint64(h) != fs.Gen {
			fs.StaleHits.Add(1)
			return nil, dahredi.ErrStale
		}
		ino = binary.BigEndian.Uint64(h[8:])
	default:
		return nil, dahredi.ErrBadHandle
	}
	n, ok := fs.nodes[ino]
	if !ok {
		fs.StaleHits.Add(1)
		return nil, dahredi.ErrStale
	}
	return n, nil
}

func (fs *FS) Root(r *dahredi.Request) (dahredi.FileHandle, error) { return fs.fh(1), nil }

func (fs *FS) GetAttr(r *dahredi.Request, h dahredi.FileHandle, want dahredi.AttrMask) (*dahredi.Attrs, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	n, err := fs.nodeLocked(h)
	if err != nil {
		return nil, err
	}
	a := n.attrs
	return &a, nil
}

func (fs *FS) Lookup(r *dahredi.Request, dir dahredi.FileHandle, name string) (dahredi.FileHandle, *dahredi.Attrs, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	n, err := fs.nodeLocked(dir)
	if err != nil {
		return nil, nil, err
	}
	if n.attrs.Type != dahredi.TypeDir {
		return nil, nil, dahredi.ErrNotDir
	}
	ino, ok := n.children[name]
	if !ok {
		return nil, nil, dahredi.ErrNoEnt
	}
	a := fs.nodes[ino].attrs
	return fs.fh(ino), &a, nil
}

func (fs *FS) LookupParent(r *dahredi.Request, dir dahredi.FileHandle) (dahredi.FileHandle, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	n, err := fs.nodeLocked(dir)
	if err != nil {
		return nil, err
	}
	return fs.fh(n.parent), nil
}

func (fs *FS) ReadDir(r *dahredi.Request, dir dahredi.FileHandle, args dahredi.ReadDirArgs, emit func(dahredi.DirEntry) bool) (dahredi.ReadDirResult, error) {
	fs.mu.Lock()
	n, err := fs.nodeLocked(dir)
	if err != nil {
		fs.mu.Unlock()
		return dahredi.ReadDirResult{}, err
	}
	if n.attrs.Type != dahredi.TypeDir {
		fs.mu.Unlock()
		return dahredi.ReadDirResult{}, dahredi.ErrNotDir
	}
	names := make([]string, 0, len(n.children))
	for name := range n.children {
		names = append(names, name)
	}
	sort.Strings(names)
	var ents []dahredi.DirEntry
	for i, name := range names {
		cookie := uint64(i) + 3
		if cookie <= args.Cookie {
			continue
		}
		c := fs.nodes[n.children[name]]
		a := c.attrs
		ents = append(ents, dahredi.DirEntry{Name: name, Cookie: cookie, Handle: fs.fh(c.ino), Attrs: &a})
	}
	fs.mu.Unlock()
	for _, ent := range ents {
		if !emit(ent) {
			break
		}
	}
	return dahredi.ReadDirResult{}, nil
}

func (fs *FS) Read(r *dahredi.Request, h dahredi.FileHandle, off uint64, p []byte) (int, bool, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	n, err := fs.nodeLocked(h)
	if err != nil {
		return 0, false, err
	}
	switch n.attrs.Type {
	case dahredi.TypeReg:
	case dahredi.TypeDir:
		return 0, false, dahredi.ErrIsDir
	default:
		return 0, false, dahredi.ErrInval
	}
	if off >= uint64(len(n.data)) {
		return 0, true, nil
	}
	c := copy(p, n.data[off:])
	return c, off+uint64(c) >= uint64(len(n.data)), nil
}

func (fs *FS) ReadLink(r *dahredi.Request, h dahredi.FileHandle) (string, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	n, err := fs.nodeLocked(h)
	if err != nil {
		return "", err
	}
	if n.attrs.Type != dahredi.TypeSymlink {
		return "", dahredi.ErrInval
	}
	return n.target, nil
}

// Delegator returns an dahredi.Delegator for fs using fs.DelegatePolicy.
func (fs *FS) Delegator() dahredi.Delegator { return delegator{fs} }

type delegator struct{ fs *FS }

func (d delegator) Delegate(r *dahredi.Request, h dahredi.FileHandle, a *dahredi.Attrs) dahredi.Delegation {
	d.fs.mu.Lock()
	n, err := d.fs.nodeLocked(h)
	d.fs.mu.Unlock()
	if err != nil || d.fs.DelegatePolicy == nil {
		return dahredi.Delegation{}
	}
	return d.fs.DelegatePolicy(n.path, a)
}

// WithDelegator wraps fs in an FS that also implements dahredi.Delegator.
func (fs *FS) WithDelegator() dahredi.FS {
	return struct {
		*FS
		delegator
	}{fs, delegator{fs}}
}
