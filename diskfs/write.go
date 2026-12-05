// Copyright (c) 2026 fleetnfs authors
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

package diskfs

import (
	nfsv4 "github.com/thisisikiii/fleetnfs"
	"golang.org/x/sys/unix"
)

// Write implements nfsv4.WriteFS.
func (f *FS) Write(r *nfsv4.Request, fh nfsv4.FileHandle, off uint64, p []byte, stable bool) (int, error) {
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
	if stable {
		if err := unix.Fdatasync(fd); err != nil {
			return n, err
		}
	}
	return n, nil
}

// Commit implements nfsv4.WriteFS.
func (f *FS) Commit(r *nfsv4.Request, fh nfsv4.FileHandle) error {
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

// Create implements nfsv4.WriteFS.
func (f *FS) Create(r *nfsv4.Request, dir nfsv4.FileHandle, name string, typ nfsv4.FileType, target string, dev nfsv4.Device, sa *nfsv4.SetAttrs) (fh nfsv4.FileHandle, a *nfsv4.Attrs, err error) {
	e, err := f.get(dir)
	if err != nil {
		return nil, nil, err
	}
	defer f.put(e)
	mode := uint32(0o644)
	if typ == nfsv4.TypeDir {
		mode = 0o755
	}
	if sa != nil && sa.Mode != nil {
		mode = *sa.Mode
	}
	err = f.asUser(r, func() error {
		dfd := e.pathFd
		var err error
		switch typ {
		case nfsv4.TypeReg:
			var fd int
			fd, err = unix.Openat(dfd, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
			if err == nil {
				unix.Close(fd)
			}
		case nfsv4.TypeDir:
			err = unix.Mkdirat(dfd, name, mode)
		case nfsv4.TypeSymlink:
			err = unix.Symlinkat(target, dfd, name)
		case nfsv4.TypeFIFO:
			err = unix.Mknodat(dfd, name, unix.S_IFIFO|mode, 0)
		case nfsv4.TypeSocket:
			err = unix.Mknodat(dfd, name, unix.S_IFSOCK|mode, 0)
		case nfsv4.TypeBlock:
			err = unix.Mknodat(dfd, name, unix.S_IFBLK|mode, int(unix.Mkdev(dev.Major, dev.Minor)))
		case nfsv4.TypeChar:
			err = unix.Mknodat(dfd, name, unix.S_IFCHR|mode, int(unix.Mkdev(dev.Major, dev.Minor)))
		default:
			err = nfsv4.ErrBadType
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
			if a, err = f.GetAttr(r, fh, nfsv4.AttrMask{}); err != nil {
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

// Remove implements nfsv4.WriteFS.
func (f *FS) Remove(r *nfsv4.Request, dir nfsv4.FileHandle, name string) error {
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
	if err == nil && key != "" {
		f.forget(key)
	}
	return err
}

// Rename implements nfsv4.WriteFS.
func (f *FS) Rename(r *nfsv4.Request, oldDir nfsv4.FileHandle, oldName string, newDir nfsv4.FileHandle, newName string) error {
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
	if err == nil && replaced != "" && replaced != f.handleKey(nd.pathFd, newName) {
		f.forget(replaced)
	}
	return err
}

// Link implements nfsv4.WriteFS.
func (f *FS) Link(r *nfsv4.Request, fh nfsv4.FileHandle, dir nfsv4.FileHandle, name string) error {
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
	return f.asUser(r, func() error {
		// Through /proc, so no CAP_DAC_READ_SEARCH is needed (AT_EMPTY_PATH
		// would need it, and asUser drops it).
		return unix.Linkat(unix.AT_FDCWD, procPath(src.pathFd), d.pathFd, name, unix.AT_SYMLINK_FOLLOW)
	})
}

// SetAttr implements nfsv4.WriteFS.
func (f *FS) SetAttr(r *nfsv4.Request, fh nfsv4.FileHandle, sa *nfsv4.SetAttrs) error {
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
			return nfsv4.ErrInval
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
	return f.asUser(r, func() error {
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
}

// readOnly serves an FS without WriteFS.
type readOnly struct{ f *FS }

func (o readOnly) Root(r *nfsv4.Request) (nfsv4.FileHandle, error) { return o.f.Root(r) }
func (o readOnly) GetAttr(r *nfsv4.Request, fh nfsv4.FileHandle, w nfsv4.AttrMask) (*nfsv4.Attrs, error) {
	return o.f.GetAttr(r, fh, w)
}
func (o readOnly) Lookup(r *nfsv4.Request, d nfsv4.FileHandle, n string) (nfsv4.FileHandle, *nfsv4.Attrs, error) {
	return o.f.Lookup(r, d, n)
}
func (o readOnly) LookupParent(r *nfsv4.Request, d nfsv4.FileHandle) (nfsv4.FileHandle, error) {
	return o.f.LookupParent(r, d)
}
func (o readOnly) ReadDir(r *nfsv4.Request, d nfsv4.FileHandle, a nfsv4.ReadDirArgs, emit func(nfsv4.DirEntry) bool) (nfsv4.ReadDirResult, error) {
	return o.f.ReadDir(r, d, a, emit)
}
func (o readOnly) Read(r *nfsv4.Request, fh nfsv4.FileHandle, off uint64, p []byte) (int, bool, error) {
	return o.f.Read(r, fh, off, p)
}
func (o readOnly) ReadLink(r *nfsv4.Request, fh nfsv4.FileHandle) (string, error) {
	return o.f.ReadLink(r, fh)
}
func (o readOnly) StatFS(r *nfsv4.Request, fh nfsv4.FileHandle) (*nfsv4.FSStat, error) {
	return o.f.StatFS(r, fh)
}
func (o readOnly) Access(r *nfsv4.Request, fh nfsv4.FileHandle, a *nfsv4.Attrs, req uint32) (uint32, error) {
	return o.f.Access(r, fh, a, req)
}
