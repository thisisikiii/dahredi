// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

package diskfs

import (
	"github.com/thisisikiii/dahredi"
	"golang.org/x/sys/unix"
)

// Write implements dahredi.WriteFS.
func (f *FS) Write(r *dahredi.Request, fh dahredi.FileHandle, off uint64, p []byte, stable bool) (int, error) {
	e, fd, _, err := f.openIO(r, fh, true)
	if err != nil {
		return 0, err
	}
	defer f.put(e)
	n := 0
	for n < len(p) {
		m, err := unix.Pwrite(fd, p[n:], int64(off)+int64(n))
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return n, err
		}
		n += m
	}
	f.changed(e)
	if stable {
		if err := unix.Fdatasync(fd); err != nil {
			return n, err
		}
	}
	return n, nil
}

// Commit implements dahredi.WriteFS.
func (f *FS) Commit(r *dahredi.Request, fh dahredi.FileHandle) error {
	e, err := f.get(fh)
	if err != nil {
		return err
	}
	defer f.put(e)
	fd, err := e.ioFd(false) // returns the write descriptor if there is one
	if err != nil {
		return err
	}
	return unix.Fsync(fd)
}

// Create implements dahredi.WriteFS.
func (f *FS) Create(r *dahredi.Request, dir dahredi.FileHandle, name string, typ dahredi.FileType, target string, dev dahredi.Device, sa *dahredi.SetAttrs) (fh dahredi.FileHandle, a *dahredi.Attrs, err error) {
	e, err := f.get(dir)
	if err != nil {
		return nil, nil, err
	}
	defer f.put(e)
	mode := uint32(0o644)
	if typ == dahredi.TypeDir {
		mode = 0o755
	}
	if sa != nil && sa.Mode != nil {
		mode = *sa.Mode
	}
	err = f.asUser(r, func() error {
		dfd := e.pathFd
		var err error
		switch typ {
		case dahredi.TypeReg:
			var fd int
			fd, err = unix.Openat(dfd, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
			if err == nil {
				unix.Close(fd)
			}
		case dahredi.TypeDir:
			err = unix.Mkdirat(dfd, name, mode)
		case dahredi.TypeSymlink:
			err = unix.Symlinkat(target, dfd, name)
		case dahredi.TypeFIFO:
			err = unix.Mknodat(dfd, name, unix.S_IFIFO|mode, 0)
		case dahredi.TypeSocket:
			err = unix.Mknodat(dfd, name, unix.S_IFSOCK|mode, 0)
		case dahredi.TypeBlock:
			err = unix.Mknodat(dfd, name, unix.S_IFBLK|mode, int(unix.Mkdev(dev.Major, dev.Minor)))
		case dahredi.TypeChar:
			err = unix.Mknodat(dfd, name, unix.S_IFCHR|mode, int(unix.Mkdev(dev.Major, dev.Minor)))
		default:
			err = dahredi.ErrBadType
		}
		if err != nil {
			return err
		}
		fh, a, err = f.child(dfd, name)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	f.changed(e)
	// Apply what the create itself didn't: ownership, size, times.
	if sa != nil {
		rest := *sa
		rest.Mode = nil
		if rest.UID != nil && *rest.UID == a.UID {
			rest.UID = nil
		}
		if rest.GID != nil && *rest.GID == a.GID {
			rest.GID = nil
		}
		if rest.Size != nil && *rest.Size == 0 {
			rest.Size = nil
		}
		if !rest.IsEmpty() {
			if err := f.SetAttr(r, fh, &rest); err != nil {
				return nil, nil, err
			}
			if a, err = f.GetAttr(r, fh, dahredi.AttrMask{}); err != nil {
				return nil, nil, err
			}
		}
	}
	return fh, a, nil
}

// handleKey returns the cache key of name in dirfd, or "".
func (f *FS) handleKey(dirfd int, name string) string {
	h, mnt, err := unix.NameToHandleAt(dirfd, name, 0)
	if err != nil || mnt != f.mountID {
		return ""
	}
	return string(f.encode(h))
}

// Remove implements dahredi.WriteFS.
func (f *FS) Remove(r *dahredi.Request, dir dahredi.FileHandle, name string) error {
	e, err := f.get(dir)
	if err != nil {
		return err
	}
	defer f.put(e)
	key := f.handleKey(e.pathFd, name)
	err = f.asUser(r, func() error {
		err := unix.Unlinkat(e.pathFd, name, 0)
		if err == unix.EISDIR {
			err = unix.Unlinkat(e.pathFd, name, unix.AT_REMOVEDIR)
		}
		return err
	})
	if err == nil {
		f.changed(e)
		if key != "" {
			f.forget(key)
		}
	}
	return err
}

// Rename implements dahredi.WriteFS.
func (f *FS) Rename(r *dahredi.Request, oldDir dahredi.FileHandle, oldName string, newDir dahredi.FileHandle, newName string) error {
	od, err := f.get(oldDir)
	if err != nil {
		return err
	}
	defer f.put(od)
	nd, err := f.get(newDir)
	if err != nil {
		return err
	}
	defer f.put(nd)
	replaced := f.handleKey(nd.pathFd, newName)
	err = f.asUser(r, func() error {
		return unix.Renameat(od.pathFd, oldName, nd.pathFd, newName)
	})
	if err == nil {
		f.changed(od)
		f.changed(nd)
		if replaced != "" && replaced != f.handleKey(nd.pathFd, newName) {
			f.forget(replaced)
		}
	}
	return err
}

// Link implements dahredi.WriteFS.
func (f *FS) Link(r *dahredi.Request, fh dahredi.FileHandle, dir dahredi.FileHandle, name string) error {
	src, err := f.get(fh)
	if err != nil {
		return err
	}
	defer f.put(src)
	d, err := f.get(dir)
	if err != nil {
		return err
	}
	defer f.put(d)
	err = f.asUser(r, func() error {
		// Through /proc, so no CAP_DAC_READ_SEARCH is needed (AT_EMPTY_PATH
		// would need it, and asUser drops it).
		return unix.Linkat(unix.AT_FDCWD, procPath(src.pathFd), d.pathFd, name, unix.AT_SYMLINK_FOLLOW)
	})
	if err == nil {
		f.changed(d)
	}
	return err
}

// SetAttr implements dahredi.WriteFS.
func (f *FS) SetAttr(r *dahredi.Request, fh dahredi.FileHandle, sa *dahredi.SetAttrs) error {
	e, err := f.get(fh)
	if err != nil {
		return err
	}
	defer f.put(e)
	st, err := statxAt(e.pathFd, "")
	if err != nil {
		return err
	}
	isLink := uint32(st.Mode)&unix.S_IFMT == unix.S_IFLNK
	p := procPath(e.pathFd)

	if sa.Size != nil {
		if uint32(st.Mode)&unix.S_IFMT != unix.S_IFREG {
			return dahredi.ErrInval
		}
		trunc := func() error { return unix.Truncate(p, int64(*sa.Size)) }
		if c := f.cred(r); c.uid == st.Uid {
			// Owners may truncate files they can't write by mode, as
			// with ftruncate on a file opened before a chmod.
			err = trunc()
		} else {
			err = f.asUser(r, trunc)
		}
		if err != nil {
			return err
		}
	}
	err = f.asUser(r, func() error {
		if sa.UID != nil || sa.GID != nil {
			uid, gid := -1, -1
			if sa.UID != nil {
				uid = int(*sa.UID)
			}
			if sa.GID != nil {
				gid = int(*sa.GID)
			}
			if err := unix.Fchownat(e.pathFd, "", uid, gid, unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return err
			}
		}
		if sa.Mode != nil && !isLink {
			if err := unix.Fchmodat(unix.AT_FDCWD, p, *sa.Mode, 0); err != nil {
				return err
			}
		}
		if (sa.ATime != nil || sa.ATimeNow || sa.MTime != nil || sa.MTimeNow) && !isLink {
			t := []unix.Timespec{{Nsec: unix.UTIME_OMIT}, {Nsec: unix.UTIME_OMIT}}
			switch {
			case sa.ATimeNow:
				t[0].Nsec = unix.UTIME_NOW
			case sa.ATime != nil:
				t[0] = unix.NsecToTimespec(sa.ATime.UnixNano())
			}
			switch {
			case sa.MTimeNow:
				t[1].Nsec = unix.UTIME_NOW
			case sa.MTime != nil:
				t[1] = unix.NsecToTimespec(sa.MTime.UnixNano())
			}
			if err := unix.UtimesNanoAt(unix.AT_FDCWD, p, t, 0); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		f.changed(e)
	}
	return err
}

// readOnly serves an FS without WriteFS.
type readOnly struct{ f *FS }

func (o readOnly) Root(r *dahredi.Request) (dahredi.FileHandle, error) { return o.f.Root(r) }
func (o readOnly) GetAttr(r *dahredi.Request, fh dahredi.FileHandle, w dahredi.AttrMask) (*dahredi.Attrs, error) {
	return o.f.GetAttr(r, fh, w)
}
func (o readOnly) Lookup(r *dahredi.Request, d dahredi.FileHandle, n string) (dahredi.FileHandle, *dahredi.Attrs, error) {
	return o.f.Lookup(r, d, n)
}
func (o readOnly) LookupParent(r *dahredi.Request, d dahredi.FileHandle) (dahredi.FileHandle, error) {
	return o.f.LookupParent(r, d)
}
func (o readOnly) ReadDir(r *dahredi.Request, d dahredi.FileHandle, a dahredi.ReadDirArgs, emit func(dahredi.DirEntry) bool) (dahredi.ReadDirResult, error) {
	return o.f.ReadDir(r, d, a, emit)
}
func (o readOnly) Read(r *dahredi.Request, fh dahredi.FileHandle, off uint64, p []byte) (int, bool, error) {
	return o.f.Read(r, fh, off, p)
}
func (o readOnly) ReadLink(r *dahredi.Request, fh dahredi.FileHandle) (string, error) {
	return o.f.ReadLink(r, fh)
}
func (o readOnly) StatFS(r *dahredi.Request, fh dahredi.FileHandle) (*dahredi.FSStat, error) {
	return o.f.StatFS(r, fh)
}
func (o readOnly) Access(r *dahredi.Request, fh dahredi.FileHandle, a *dahredi.Attrs, req uint32) (uint32, error) {
	return o.f.Access(r, fh, a, req)
}
