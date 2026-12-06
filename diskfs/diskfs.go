// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

// Package diskfs serves a local directory read-write over NFSv4.1.
//
// Filehandles are kernel file handles (name_to_handle_at), like the Linux
// kernel NFS server and NFS-Ganesha's VFS backend use, so they survive
// renames and server restarts. Each one carries an HMAC so clients can
// only use handles the server issued: open_by_handle_at could otherwise
// open any inode of the underlying filesystem, outside the export.
//
// Operations run with the caller's AUTH_SYS identity (per-thread fsuid,
// fsgid and groups), so the kernel enforces permissions and new files get
// the caller's ownership. The process must run as root (it needs
// CAP_DAC_READ_SEARCH for open_by_handle_at).
package diskfs

import (
	"container/list"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thisisikiii/dahredi"
	"golang.org/x/sys/unix"
)

// Options configure New.
type Options struct {
	// Secret is the HMAC key for filehandles. Keep it across restarts
	// (clients hold filehandles forever) and private. At least 16 bytes.
	Secret []byte

	// Squash maps client identities: "none" (trust AUTH_SYS), "root"
	// (uid 0 becomes Anon) or "all" (everyone becomes Anon).
	Squash string

	// AnonUID and AnonGID are the identity squashed users get.
	AnonUID, AnonGID uint32

	// ReadOnly serves the directory without WriteFS.
	ReadOnly bool

	// MaxOpen caps cached file descriptors (default 4096).
	MaxOpen int

	// OnChange, if set, is called after each successful change with the
	// top-level directory (the share) the change is in. Changes to the
	// export root itself are not reported. It must be fast.
	OnChange func(share string)
}

// FS is a local directory served over NFS.
type FS struct {
	root    string
	rootAbs string // root as the kernel names it, for OnChange
	rootFd  int    // the export root, also the mount fd for open_by_handle_at
	mountID int
	rootFH  dahredi.FileHandle
	key     []byte
	opts    Options

	mu    sync.Mutex
	cache map[string]*entry
	lru   *list.List
}

// entry is a cached open object.
type entry struct {
	key    string
	pathFd int // O_PATH
	elem   *list.Element
	refs   int
	gone   bool // evicted while in use: close on last put

	mu  sync.Mutex // guards rfd, wfd creation
	rfd int        // O_RDONLY, or -1
	wfd int        // O_RDWR, or -1
}

const handleVersion = 1
const macLen = 8

// New returns an FS serving dir. In read-only mode the result doesn't
// implement dahredi.WriteFS.
func New(dir string, opts Options) (dahredi.FS, error) {
	if len(opts.Secret) < 16 {
		return nil, errors.New("diskfs: secret must be at least 16 bytes")
	}
	switch opts.Squash {
	case "":
		opts.Squash = "none"
	case "none", "root", "all":
	default:
		return nil, fmt.Errorf("diskfs: bad squash mode %q", opts.Squash)
	}
	if opts.MaxOpen <= 0 {
		opts.MaxOpen = 4096
	}
	// Not O_PATH: open_by_handle_at rejects O_PATH mount descriptors.
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("diskfs: open %s: %w", dir, err)
	}
	h, mnt, err := unix.NameToHandleAt(fd, "", unix.AT_EMPTY_PATH)
	if err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("diskfs: %s: filesystem has no file handles: %w", dir, err)
	}
	abs, err := os.Readlink(procPath(fd))
	if err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("diskfs: %s: %w", dir, err)
	}
	f := &FS{
		root:    dir,
		rootAbs: abs,
		rootFd:  fd,
		mountID: mnt,
		key:     opts.Secret,
		opts:    opts,
		cache:   make(map[string]*entry),
		lru:     list.New(),
	}
	f.rootFH = f.encode(h)
	if _, err := f.decode(f.rootFH); err != nil {
		return nil, err
	}
	if opts.ReadOnly {
		return readOnly{f}, nil
	}
	return f, nil
}

// encode turns a kernel handle into a signed NFS filehandle:
// version(1) type(4) handle(n) mac(8).
func (f *FS) encode(h unix.FileHandle) dahredi.FileHandle {
	b := make([]byte, 0, 1+4+len(h.Bytes())+macLen)
	b = append(b, handleVersion)
	b = binary.BigEndian.AppendUint32(b, uint32(h.Type()))
	b = append(b, h.Bytes()...)
	return append(b, f.mac(b)...)
}

func (f *FS) mac(b []byte) []byte {
	m := hmac.New(sha256.New, f.key)
	m.Write(b)
	return m.Sum(nil)[:macLen]
}

func (f *FS) decode(fh dahredi.FileHandle) (unix.FileHandle, error) {
	if len(fh) < 1+4+macLen || fh[0] != handleVersion || len(fh) > dahredi.MaxFileHandleSize {
		return unix.FileHandle{}, dahredi.ErrBadHandle
	}
	body, sum := fh[:len(fh)-macLen], fh[len(fh)-macLen:]
	if !hmac.Equal(sum, f.mac(body)) {
		return unix.FileHandle{}, dahredi.ErrBadHandle
	}
	return unix.NewFileHandle(int32(binary.BigEndian.Uint32(body[1:5])), body[5:]), nil
}

// get returns the cached entry for fh, opening it if needed. Call put
// when done.
func (f *FS) get(fh dahredi.FileHandle) (*entry, error) {
	key := string(fh)
	f.mu.Lock()
	if e := f.cache[key]; e != nil {
		e.refs++
		f.lru.MoveToFront(e.elem)
		f.mu.Unlock()
		return e, nil
	}
	f.mu.Unlock()

	h, err := f.decode(fh)
	if err != nil {
		return nil, err
	}
	fd, err := unix.OpenByHandleAt(f.rootFd, h, unix.O_PATH|unix.O_CLOEXEC)
	if err != nil {
		if err == unix.ENOENT {
			err = unix.ESTALE
		}
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if e := f.cache[key]; e != nil { // lost a race
		unix.Close(fd)
		e.refs++
		f.lru.MoveToFront(e.elem)
		return e, nil
	}
	e := &entry{key: key, pathFd: fd, refs: 1, rfd: -1, wfd: -1}
	e.elem = f.lru.PushFront(e)
	f.cache[key] = e
	for f.lru.Len() > f.opts.MaxOpen {
		old := f.lru.Back().Value.(*entry)
		f.dropLocked(old)
	}
	return e, nil
}

func (f *FS) put(e *entry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e.refs--
	if e.gone && e.refs == 0 {
		e.close()
	}
}

// dropLocked removes e from the cache, closing it now or when the last
// user is done.
func (f *FS) dropLocked(e *entry) {
	if e.gone {
		return
	}
	f.lru.Remove(e.elem)
	delete(f.cache, e.key)
	e.gone = true
	if e.refs == 0 {
		e.close()
	}
}

// forget drops the cached entry for key, if any, so a removed file's
// space isn't held by the cache.
func (f *FS) forget(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e := f.cache[key]; e != nil {
		f.dropLocked(e)
	}
}

func (e *entry) close() {
	for _, fd := range []int{e.pathFd, e.rfd, e.wfd} {
		if fd >= 0 {
			unix.Close(fd)
		}
	}
}

func procPath(fd int) string { return "/proc/self/fd/" + strconv.Itoa(fd) }

// changed reports a change under e to Options.OnChange, naming the share
// (the top-level directory) e lies in.
func (f *FS) changed(e *entry) {
	if f.opts.OnChange == nil {
		return
	}
	p, err := os.Readlink(procPath(e.pathFd))
	if err != nil {
		return
	}
	rel, ok := strings.CutPrefix(p, strings.TrimSuffix(f.rootAbs, "/")+"/")
	if share, _, _ := strings.Cut(rel, "/"); ok && share != "" {
		f.opts.OnChange(share)
	}
}

// ioFd returns a descriptor for reading, or for writing if write is set.
// Files are opened for writing only when first written, so the server
// doesn't make executables busy (ETXTBSY) for local users.
func (e *entry) ioFd(write bool) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.wfd >= 0 {
		return e.wfd, nil
	}
	if !write && e.rfd >= 0 {
		return e.rfd, nil
	}
	flags := unix.O_RDONLY
	if write {
		flags = unix.O_RDWR
	}
	fd, err := unix.Open(procPath(e.pathFd), flags|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
	if err != nil {
		return -1, err
	}
	// Clients read ahead with many parallel READs that arrive slightly out
	// of order; a larger kernel readahead window keeps the disk streaming.
	unix.Fadvise(fd, 0, 0, unix.FADV_SEQUENTIAL)
	if write {
		e.wfd = fd
	} else {
		e.rfd = fd
	}
	return fd, nil
}

// cred is a squashed caller identity.
type cred struct {
	uid, gid uint32
	groups   []int
}

func (f *FS) cred(r *dahredi.Request) cred {
	c := r.Cred
	anon := cred{uid: f.opts.AnonUID, gid: f.opts.AnonGID}
	if c.Flavor != 1 { // not AUTH_SYS
		return anon
	}
	switch f.opts.Squash {
	case "all":
		return anon
	case "root":
		if c.UID == 0 {
			return anon
		}
	}
	g := make([]int, len(c.GIDs))
	for i, x := range c.GIDs {
		g[i] = int(x)
	}
	return cred{uid: c.UID, gid: c.GID, groups: g}
}

// asUser runs fn on a locked OS thread with the caller's filesystem
// identity, so the kernel checks permissions and assigns ownership.
func (f *FS) asUser(r *dahredi.Request, fn func() error) error {
	c := f.cred(r)
	if c.uid == 0 && c.gid == 0 {
		return fn()
	}
	runtime.LockOSThread()
	if err := unix.Setgroups(c.groups); err != nil {
		runtime.UnlockOSThread()
		return err
	}
	unix.Setfsgid(int(c.gid))
	unix.Setfsuid(int(c.uid))
	err := fn()
	unix.Setfsuid(0)
	unix.Setfsgid(0)
	if unix.Setgroups(nil) == nil {
		runtime.UnlockOSThread()
	} // else: leave the thread locked; Go discards it when this goroutine exits
	return err
}

const statxMask = unix.STATX_BASIC_STATS | unix.STATX_BTIME

func statxAt(dirfd int, name string) (*unix.Statx_t, error) {
	var st unix.Statx_t
	flags := unix.AT_SYMLINK_NOFOLLOW | unix.AT_STATX_SYNC_AS_STAT
	if name == "" {
		flags |= unix.AT_EMPTY_PATH
	}
	if err := unix.Statx(dirfd, name, flags, statxMask, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func ts(t unix.StatxTimestamp) time.Time { return time.Unix(t.Sec, int64(t.Nsec)) }

func attrsOf(st *unix.Statx_t) *dahredi.Attrs {
	a := &dahredi.Attrs{
		Change:     uint64(st.Ctime.Sec)*1e9 + uint64(st.Ctime.Nsec),
		Size:       st.Size,
		SpaceUsed:  st.Blocks * 512,
		FileID:     st.Ino,
		Mode:       uint32(st.Mode) & 0o7777,
		NumLinks:   st.Nlink,
		UID:        st.Uid,
		GID:        st.Gid,
		RawDev:     dahredi.Device{Major: st.Rdev_major, Minor: st.Rdev_minor},
		ModTime:    ts(st.Mtime),
		ChangeTime: ts(st.Ctime),
		AccessTime: ts(st.Atime),
	}
	if st.Mask&unix.STATX_BTIME != 0 {
		a.BirthTime = ts(st.Btime)
	}
	switch uint32(st.Mode) & unix.S_IFMT {
	case unix.S_IFREG:
		a.Type = dahredi.TypeReg
	case unix.S_IFDIR:
		a.Type = dahredi.TypeDir
	case unix.S_IFLNK:
		a.Type = dahredi.TypeSymlink
	case unix.S_IFBLK:
		a.Type = dahredi.TypeBlock
	case unix.S_IFCHR:
		a.Type = dahredi.TypeChar
	case unix.S_IFSOCK:
		a.Type = dahredi.TypeSocket
	case unix.S_IFIFO:
		a.Type = dahredi.TypeFIFO
	}
	return a
}

// Root implements dahredi.FS.
func (f *FS) Root(r *dahredi.Request) (dahredi.FileHandle, error) { return f.rootFH, nil }

// GetAttr implements dahredi.FS.
func (f *FS) GetAttr(r *dahredi.Request, fh dahredi.FileHandle, want dahredi.AttrMask) (*dahredi.Attrs, error) {
	e, err := f.get(fh)
	if err != nil {
		return nil, err
	}
	defer f.put(e)
	st, err := statxAt(e.pathFd, "")
	if err != nil {
		return nil, err
	}
	return attrsOf(st), nil
}

// child returns the handle and attributes of name in the open directory
// dirfd. Objects on other mounts are refused: their handles wouldn't
// resolve against the export's mount.
func (f *FS) child(dirfd int, name string) (dahredi.FileHandle, *dahredi.Attrs, error) {
	h, mnt, err := unix.NameToHandleAt(dirfd, name, 0)
	if err != nil {
		return nil, nil, err
	}
	if mnt != f.mountID {
		return nil, nil, dahredi.ErrAccess
	}
	st, err := statxAt(dirfd, name)
	if err != nil {
		return nil, nil, err
	}
	return f.encode(h), attrsOf(st), nil
}

// Lookup implements dahredi.FS.
func (f *FS) Lookup(r *dahredi.Request, dir dahredi.FileHandle, name string) (fh dahredi.FileHandle, a *dahredi.Attrs, err error) {
	e, err := f.get(dir)
	if err != nil {
		return nil, nil, err
	}
	defer f.put(e)
	err = f.asUser(r, func() error {
		fh, a, err = f.child(e.pathFd, name)
		return err
	})
	return fh, a, err
}

// LookupParent implements dahredi.FS.
func (f *FS) LookupParent(r *dahredi.Request, dir dahredi.FileHandle) (dahredi.FileHandle, error) {
	e, err := f.get(dir)
	if err != nil {
		return nil, err
	}
	defer f.put(e)
	fd, err := unix.Openat(e.pathFd, "..", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	h, mnt, err := unix.NameToHandleAt(fd, "", unix.AT_EMPTY_PATH)
	if err != nil {
		return nil, err
	}
	if mnt != f.mountID {
		return nil, dahredi.ErrAccess
	}
	return f.encode(h), nil
}

// ReadDir implements dahredi.FS. Cookies are the directory's own seek
// offsets plus 3 (0-2 are reserved), so they stay valid across changes.
func (f *FS) ReadDir(r *dahredi.Request, dir dahredi.FileHandle, args dahredi.ReadDirArgs, emit func(dahredi.DirEntry) bool) (dahredi.ReadDirResult, error) {
	e, err := f.get(dir)
	if err != nil {
		return dahredi.ReadDirResult{}, err
	}
	defer f.put(e)
	err = f.asUser(r, func() error {
		dfd, err := unix.Openat(e.pathFd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		defer unix.Close(dfd)
		if args.Cookie != 0 {
			if _, err := unix.Seek(dfd, int64(args.Cookie-3), 0); err != nil {
				return dahredi.ErrBadCookie
			}
		}
		withAttrs := !args.Want.IsEmpty()
		buf := make([]byte, 32<<10)
		for {
			n, err := unix.Getdents(dfd, buf)
			if err != nil {
				return err
			}
			if n == 0 {
				return nil
			}
			for b := buf[:n]; len(b) > 0; {
				// struct linux_dirent64: ino u64, off s64, reclen u16, type u8, name.
				reclen := int(binary.NativeEndian.Uint16(b[16:18]))
				off := binary.NativeEndian.Uint64(b[8:16])
				name := b[19:reclen]
				for i, c := range name {
					if c == 0 {
						name = name[:i]
						break
					}
				}
				b = b[reclen:]
				nm := string(name)
				if nm == "." || nm == ".." {
					continue
				}
				de := dahredi.DirEntry{Name: nm, Cookie: off + 3}
				if withAttrs {
					fh, a, err := f.child(dfd, nm)
					if err != nil {
						continue // vanished, or another mount: skip it
					}
					de.Handle, de.Attrs = fh, a
				}
				if !emit(de) {
					return nil
				}
			}
		}
	})
	return dahredi.ReadDirResult{}, err
}

// mayAccess reports whether c may read (want 4) or write (want 2) an
// object, by its mode bits. Like the kernel NFS server, owners may always
// do I/O on their files (they may have opened them before a chmod), and
// execute permission allows reading.
func mayAccess(c cred, st *unix.Statx_t, want uint32) bool {
	if c.uid == 0 || c.uid == st.Uid {
		return true
	}
	mode := uint32(st.Mode)
	var bits uint32
	switch {
	case c.gid == st.Gid || containsGID(c.groups, st.Gid):
		bits = (mode >> 3) & 7
	default:
		bits = mode & 7
	}
	if want == 4 && bits&1 != 0 {
		return true
	}
	return bits&want != 0
}

func containsGID(gs []int, g uint32) bool {
	for _, x := range gs {
		if uint32(x) == g {
			return true
		}
	}
	return false
}

// openIO checks access to the regular file fh and returns its entry,
// descriptor and stat.
func (f *FS) openIO(r *dahredi.Request, fh dahredi.FileHandle, write bool) (*entry, int, *unix.Statx_t, error) {
	e, err := f.get(fh)
	if err != nil {
		return nil, -1, nil, err
	}
	st, err := statxAt(e.pathFd, "")
	if err != nil {
		f.put(e)
		return nil, -1, nil, err
	}
	switch uint32(st.Mode) & unix.S_IFMT {
	case unix.S_IFREG:
	case unix.S_IFDIR:
		f.put(e)
		return nil, -1, nil, dahredi.ErrIsDir
	default:
		f.put(e)
		return nil, -1, nil, dahredi.ErrInval
	}
	want := uint32(4)
	if write {
		want = 2
	}
	if !mayAccess(f.cred(r), st, want) {
		f.put(e)
		return nil, -1, nil, dahredi.ErrAccess
	}
	fd, err := e.ioFd(write)
	if err != nil {
		f.put(e)
		return nil, -1, nil, err
	}
	return e, fd, st, nil
}

// Read implements dahredi.FS.
func (f *FS) Read(r *dahredi.Request, fh dahredi.FileHandle, off uint64, p []byte) (int, bool, error) {
	e, fd, st, err := f.openIO(r, fh, false)
	if err != nil {
		return 0, false, err
	}
	defer f.put(e)
	if off >= st.Size {
		return 0, true, nil
	}
	n, err := unix.Pread(fd, p, int64(off))
	for err == unix.EINTR {
		n, err = unix.Pread(fd, p, int64(off))
	}
	if err != nil {
		return 0, false, err
	}
	eof := n < len(p) || off+uint64(n) >= st.Size
	if !eof && n >= 256<<10 {
		// Start reading the next window from disk now (asynchronous), so
		// the client's next READs find it cached.
		unix.Fadvise(fd, int64(off)+int64(n), 4<<20, unix.FADV_WILLNEED)
	}
	return n, eof, nil
}

// ReadLink implements dahredi.FS.
func (f *FS) ReadLink(r *dahredi.Request, fh dahredi.FileHandle) (string, error) {
	e, err := f.get(fh)
	if err != nil {
		return "", err
	}
	defer f.put(e)
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(e.pathFd, "", buf)
	if err != nil {
		if err == unix.ENOENT {
			return "", dahredi.ErrInval // not a symlink
		}
		return "", err
	}
	return string(buf[:n]), nil
}

// StatFS implements dahredi.StatFSer.
func (f *FS) StatFS(r *dahredi.Request, fh dahredi.FileHandle) (*dahredi.FSStat, error) {
	var s unix.Statfs_t
	if err := unix.Fstatfs(f.rootFd, &s); err != nil {
		return nil, err
	}
	bs := uint64(s.Bsize)
	return &dahredi.FSStat{
		SpaceTotal: s.Blocks * bs, SpaceFree: s.Bfree * bs, SpaceAvail: s.Bavail * bs,
		FilesTotal: s.Files, FilesFree: s.Ffree, FilesAvail: s.Ffree,
	}, nil
}

// Access implements dahredi.Accesser from the mode bits and the squashed
// identity. The kernel still checks each operation.
func (f *FS) Access(r *dahredi.Request, fh dahredi.FileHandle, a *dahredi.Attrs, req uint32) (uint32, error) {
	c := f.cred(r)
	var bits uint32
	switch {
	case c.uid == 0:
		bits = 6
		if a.Type == dahredi.TypeDir || a.Mode&0o111 != 0 {
			bits |= 1
		}
	case c.uid == a.UID:
		bits = (a.Mode >> 6) & 7
	case c.gid == a.GID || containsGID(c.groups, a.GID):
		bits = (a.Mode >> 3) & 7
	default:
		bits = a.Mode & 7
	}
	if f.opts.ReadOnly {
		bits &^= 2
	}
	var allowed uint32
	if bits&4 != 0 {
		allowed |= dahredi.AccessRead
	}
	if bits&2 != 0 {
		allowed |= dahredi.AccessModify | dahredi.AccessExtend
		if a.Type == dahredi.TypeDir {
			allowed |= dahredi.AccessDelete
		}
	}
	if bits&1 != 0 {
		if a.Type == dahredi.TypeDir {
			allowed |= dahredi.AccessLookup
		}
		allowed |= dahredi.AccessExecute
	}
	return allowed & req, nil
}
