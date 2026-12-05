// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package dahredi

import (
	"strconv"
	"strings"
	"time"

	"github.com/thisisikiii/dahredi/internal/xdr"
)

// Write support: WRITE, COMMIT, CREATE, REMOVE, RENAME, LINK and SETATTR.
// These run only when the FS implements WriteFS; otherwise they return
// NFS4ERR_ROFS (see compound.go).

const (
	stableUnstable = 0 // UNSTABLE4
	stableFileSync = 2 // FILE_SYNC4

	settimeServer = 0 // SET_TO_SERVER_TIME4
	settimeClient = 1 // SET_TO_CLIENT_TIME4
)

// rawFattr is an undecoded fattr4: its bitmap and attribute values.
type rawFattr struct {
	mask AttrMask
	vals []byte
}

func decodeRawFattr(d *xdr.Decoder) rawFattr {
	return rawFattr{mask: decodeBitmap(d), vals: d.Opaque(1 << 16)}
}

// setAttrs decodes the settable attributes in f. Attributes the server
// supports but can't set give ErrInval; unknown ones give ErrAttrNotSupp.
func (f rawFattr) setAttrs(minor uint32) (*SetAttrs, Status) {
	sa := new(SetAttrs)
	if bad := f.mask.AndNot(settableAttrs); !bad.IsEmpty() {
		if supportedAttrs(minor).ContainsAll(bad) {
			return nil, ErrInval
		}
		return nil, ErrAttrNotSupp
	}
	d := xdr.NewDecoder(f.vals)
	for _, a := range f.mask.All() {
		switch a {
		case AttrSize:
			v := d.Uint64()
			sa.Size = &v
		case AttrMode:
			v := d.Uint32() & 0o7777
			sa.Mode = &v
		case AttrOwner, AttrOwnerGroup:
			id, st := parseOwner(d.String(1024))
			if d.Err() == nil && st != OK {
				return nil, st
			}
			if a == AttrOwner {
				sa.UID = &id
			} else {
				sa.GID = &id
			}
		case AttrTimeAccessSet, AttrTimeModifySet:
			var t *time.Time
			now := false
			switch d.Uint32() {
			case settimeServer:
				now = true
			case settimeClient:
				sec := d.Int64()
				nsec := d.Uint32()
				if nsec >= 1e9 {
					return nil, ErrInval
				}
				tt := time.Unix(sec, int64(nsec))
				t = &tt
			default:
				return nil, ErrBadXDR
			}
			if a == AttrTimeAccessSet {
				sa.ATime, sa.ATimeNow = t, now
			} else {
				sa.MTime, sa.MTimeNow = t, now
			}
		}
	}
	if d.Err() != nil || d.Remaining() != 0 {
		return nil, ErrBadXDR
	}
	return sa, OK
}

// parseOwner parses an owner or owner_group string. The server sends
// numeric IDs, and the Linux and macOS clients send them back that way
// with AUTH_SYS; "uid@domain" and the names root and nobody are accepted too.
func parseOwner(s string) (uint32, Status) {
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = s[:i]
	}
	if n, err := strconv.ParseUint(s, 10, 32); err == nil {
		return uint32(n), OK
	}
	switch s {
	case "root":
		return 0, OK
	case "nobody", "nogroup":
		return 65534, OK
	}
	return 0, ErrBadOwner
}

// needWrite returns ErrROFS for a read-only FS and checks the current
// filehandle.
func (cp *compound) needWrite() Status {
	if cp.s.wfs == nil {
		return ErrROFS
	}
	return cp.needFH()
}

// changeOf returns the change attribute of fh, or 0 if unknown. It's used
// for change_info4, which clients use only to decide whether to drop
// cached directory contents.
func (cp *compound) changeOf(fh FileHandle) uint64 {
	a, err := cp.s.FS.GetAttr(&cp.req, fh, MakeAttrMask(AttrChange))
	if err != nil || a == nil {
		return 0
	}
	return a.Change
}

// encodeCinfo encodes a change_info4. It's never atomic: other changes
// may have happened between the two samples, so clients revalidate.
func encodeCinfo(e *xdr.Encoder, before, after uint64) {
	e.Bool(false)
	e.Uint64(before)
	e.Uint64(after)
}

// dropAttrs forgets the cached attributes of the current filehandle after
// changing it.
func (cp *compound) dropAttrs() {
	cp.curAttrs = nil
	cp.curAttrsWant = AttrMask{}
}

func (cp *compound) opWrite(d *xdr.Decoder, e *xdr.Encoder) Status {
	sid := decodeStateID(d)
	off := d.Uint64()
	stable := d.Uint32()
	data := d.Opaque(cp.s.maxRecordSize())
	if st := decodeErr(d); st != OK {
		return st
	}
	if st := cp.needWrite(); st != OK {
		return st
	}
	if off+uint64(len(data)) < off || off+uint64(len(data)) > 1<<63-1 {
		return ErrFBig
	}
	if st := cp.checkReadStateID(sid); st != OK {
		return st
	}
	sync := stable != stableUnstable
	n, err := cp.s.wfs.Write(&cp.req, cp.curFH, off, data, sync)
	cp.dropAttrs()
	if err != nil {
		return cp.fsErr("Write", err)
	}
	e.Uint32(uint32(n))
	if sync {
		e.Uint32(stableFileSync)
	} else {
		e.Uint32(stableUnstable)
	}
	e.FixedOpaque(cp.s.writeVerf[:])
	return OK
}

func (cp *compound) opCommit(d *xdr.Decoder, e *xdr.Encoder) Status {
	d.Uint64() // offset
	d.Uint32() // count; the whole file is committed
	if st := decodeErr(d); st != OK {
		return st
	}
	if st := cp.needWrite(); st != OK {
		return st
	}
	if err := cp.s.wfs.Commit(&cp.req, cp.curFH); err != nil {
		return cp.fsErr("Commit", err)
	}
	e.FixedOpaque(cp.s.writeVerf[:])
	return OK
}

func (cp *compound) opCreate(d *xdr.Decoder, e *xdr.Encoder) Status {
	typ := FileType(d.Uint32())
	var (
		target string
		dev    Device
	)
	switch typ {
	case TypeSymlink:
		target = d.String(d.Remaining())
	case TypeBlock, TypeChar:
		dev.Major = d.Uint32()
		dev.Minor = d.Uint32()
	}
	name := d.String(d.Remaining())
	f := decodeRawFattr(d)
	if st := decodeErr(d); st != OK {
		return st
	}
	switch typ {
	case TypeDir, TypeSymlink, TypeBlock, TypeChar, TypeSocket, TypeFIFO:
	default:
		return ErrBadType // regular files are created with OPEN
	}
	if st := cp.needWrite(); st != OK {
		return st
	}
	if st := cp.checkName(name); st != OK {
		return st
	}
	sa, st := f.setAttrs(cp.minor)
	if st != OK {
		return st
	}
	dir := cp.curFH
	before := cp.changeOf(dir)
	fh, attrs, err := cp.s.wfs.Create(&cp.req, dir, name, typ, target, dev, sa)
	if err != nil {
		return cp.fsErr("Create", err)
	}
	encodeCinfo(e, before, cp.changeOf(dir))
	encodeBitmap(e, f.mask)
	cp.setFH(fh, attrs)
	return OK
}

func (cp *compound) opRemove(d *xdr.Decoder, e *xdr.Encoder) Status {
	name := d.String(d.Remaining())
	if st := decodeErr(d); st != OK {
		return st
	}
	if st := cp.needWrite(); st != OK {
		return st
	}
	if st := cp.checkName(name); st != OK {
		return st
	}
	before := cp.changeOf(cp.curFH)
	if err := cp.s.wfs.Remove(&cp.req, cp.curFH, name); err != nil {
		return cp.fsErr("Remove", err)
	}
	cp.dropAttrs()
	encodeCinfo(e, before, cp.changeOf(cp.curFH))
	return OK
}

func (cp *compound) opRename(d *xdr.Decoder, e *xdr.Encoder) Status {
	oldName := d.String(d.Remaining())
	newName := d.String(d.Remaining())
	if st := decodeErr(d); st != OK {
		return st
	}
	if st := cp.needWrite(); st != OK {
		return st
	}
	if cp.savedFH == nil {
		return ErrNoFileHandle
	}
	if st := cp.checkName(oldName); st != OK {
		return st
	}
	if st := cp.checkName(newName); st != OK {
		return st
	}
	src, dst := cp.savedFH, cp.curFH
	srcBefore, dstBefore := cp.changeOf(src), cp.changeOf(dst)
	if err := cp.s.wfs.Rename(&cp.req, src, oldName, dst, newName); err != nil {
		return cp.fsErr("Rename", err)
	}
	cp.dropAttrs()
	encodeCinfo(e, srcBefore, cp.changeOf(src))
	encodeCinfo(e, dstBefore, cp.changeOf(dst))
	return OK
}

func (cp *compound) opLink(d *xdr.Decoder, e *xdr.Encoder) Status {
	name := d.String(d.Remaining())
	if st := decodeErr(d); st != OK {
		return st
	}
	if st := cp.needWrite(); st != OK {
		return st
	}
	if cp.savedFH == nil {
		return ErrNoFileHandle
	}
	if st := cp.checkName(name); st != OK {
		return st
	}
	dir := cp.curFH
	before := cp.changeOf(dir)
	if err := cp.s.wfs.Link(&cp.req, cp.savedFH, dir, name); err != nil {
		return cp.fsErr("Link", err)
	}
	cp.dropAttrs()
	encodeCinfo(e, before, cp.changeOf(dir))
	return OK
}

func (cp *compound) opSetAttr(d *xdr.Decoder, e *xdr.Encoder) Status {
	sid := decodeStateID(d)
	f := decodeRawFattr(d)
	if st := decodeErr(d); st != OK {
		return st
	}
	if st := cp.needWrite(); st != OK {
		return st
	}
	sa, st := f.setAttrs(cp.minor)
	if st != OK {
		return st
	}
	if sa.Size != nil {
		if st := cp.checkReadStateID(sid); st != OK {
			return st
		}
	}
	if !sa.IsEmpty() {
		err := cp.s.wfs.SetAttr(&cp.req, cp.curFH, sa)
		cp.dropAttrs()
		if err != nil {
			return cp.fsErr("SetAttr", err)
		}
	}
	encodeBitmap(e, f.mask)
	return OK
}

// openCreate implements the create part of OPEN on a writable FS. It
// returns the opened file and the attributes it set.
func (cp *compound) openCreate(dir FileHandle, name string, mode uint32, f rawFattr, verf []byte) (FileHandle, *Attrs, AttrMask, Status) {
	var sa *SetAttrs
	var set AttrMask
	switch mode {
	case createUnchecked, createGuarded, createExclusive4:
		var st Status
		if sa, st = f.setAttrs(cp.minor); st != OK {
			return nil, nil, set, st
		}
		set = f.mask
	default:
		sa = new(SetAttrs)
	}
	exclusive := mode == createExclusive || mode == createExclusive4
	if exclusive {
		if mode == createExclusive4 && !f.mask.AndNot(exclCreatAttrs).IsEmpty() {
			return nil, nil, set, ErrInval
		}
		// Keep the verifier in the times, so a retransmitted create
		// can be recognized (RFC 8881, section 18.16.3).
		at := time.Unix(int64(be32(verf[0:4])), 0)
		mt := time.Unix(int64(be32(verf[4:8])), 0)
		sa.ATime, sa.MTime = &at, &mt
	}

	for range 3 {
		if mode == createUnchecked {
			fh, attrs, err := cp.s.FS.Lookup(&cp.req, dir, name)
			if err == nil {
				// It exists: only a size change applies (O_TRUNC).
				if sa.Size != nil {
					if err := cp.s.wfs.SetAttr(&cp.req, fh, &SetAttrs{Size: sa.Size}); err != nil {
						return nil, nil, set, cp.fsErr("SetAttr", err)
					}
					attrs = nil
					return fh, attrs, MakeAttrMask(AttrSize), OK
				}
				return fh, attrs, AttrMask{}, OK
			}
			if st := cp.fsErr("Lookup", err); st != ErrNoEnt {
				return nil, nil, set, st
			}
		}
		fh, attrs, err := cp.s.wfs.Create(&cp.req, dir, name, TypeReg, "", Device{}, sa)
		if err == nil {
			return fh, attrs, set, OK
		}
		st := cp.fsErr("Create", err)
		if st != ErrExist || mode == createGuarded {
			return nil, nil, set, st
		}
		if exclusive {
			fh, attrs, err := cp.s.FS.Lookup(&cp.req, dir, name)
			if err != nil {
				return nil, nil, set, cp.fsErr("Lookup", err)
			}
			if attrs == nil {
				if attrs, err = cp.s.FS.GetAttr(&cp.req, fh, basicAttrs); err != nil {
					return nil, nil, set, cp.fsErr("GetAttr", err)
				}
			}
			if attrs.Type == TypeReg && uint32(attrs.AccessTime.Unix()) == be32(verf[0:4]) &&
				uint32(attrs.ModTime.Unix()) == be32(verf[4:8]) {
				return fh, attrs, set, OK // a retransmission of our create
			}
			return nil, nil, set, ErrExist
		}
		// Unchecked create raced with another creator: open theirs.
	}
	return nil, nil, set, ErrDelay
}

func be32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}
