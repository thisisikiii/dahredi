// Copyright (c) 2026 fleetnfs authors
// SPDX-License-Identifier: BSD-3-Clause

package nfsv4

import "github.com/thisisikiii/fleetnfs/internal/xdr"

// lockRange is a held byte range [start, end). end is ^0 for "to the end
// of the file".
type lockRange struct {
	start, end uint64
	write      bool
}

// lockEnd returns the exclusive end of a LOCK range.
func lockEnd(off, length uint64) uint64 {
	if length == ^uint64(0) || off+length < off {
		return ^uint64(0)
	}
	return off + length
}

// cutRange removes [start, end) from rs, splitting ranges as needed
// (POSIX unlock semantics).
func cutRange(rs []lockRange, start, end uint64) []lockRange {
	out := rs[:0:0]
	for _, r := range rs {
		if r.end <= start || end <= r.start {
			out = append(out, r)
			continue
		}
		if r.start < start {
			out = append(out, lockRange{r.start, start, r.write})
		}
		if end < r.end {
			out = append(out, lockRange{end, r.end, r.write})
		}
	}
	return out
}

// lockConflictLocked returns a lock of another owner that conflicts with
// the requested range, and its range. The owner is identified by client
// ID and lock owner bytes.
func (m *stateManager) lockConflictLocked(fh string, clientID uint64, owner string, start, end uint64, write bool) (*lockState, lockRange) {
	for l := range m.lockers[fh] {
		if l.client.id == clientID && l.key.owner == owner {
			continue
		}
		for _, r := range l.ranges {
			if r.start < end && start < r.end && (write || r.write) {
				return l, r
			}
		}
	}
	return nil, lockRange{}
}

// addLockRangeLocked records that l holds [start, end), replacing what l
// held of that range before (a lock upgrade or downgrade).
func (m *stateManager) addLockRangeLocked(l *lockState, start, end uint64, write bool) {
	l.ranges = append(cutRange(l.ranges, start, end), lockRange{start, end, write})
	set := m.lockers[l.key.fh]
	if set == nil {
		set = make(map[*lockState]bool)
		m.lockers[l.key.fh] = set
	}
	set[l] = true
}

// dropLocksLocked releases every range l holds.
func (m *stateManager) dropLocksLocked(l *lockState) {
	l.ranges = nil
	if set := m.lockers[l.key.fh]; set != nil {
		delete(set, l)
		if len(set) == 0 {
			delete(m.lockers, l.key.fh)
		}
	}
}

// encodeLockDenied encodes a LOCK4denied for the conflicting lock.
func encodeLockDenied(e *xdr.Encoder, l *lockState, r lockRange) {
	e.Uint64(r.start)
	if r.end == ^uint64(0) {
		e.Uint64(^uint64(0))
	} else {
		e.Uint64(r.end - r.start)
	}
	if r.write {
		e.Uint32(lockTypeWrite)
	} else {
		e.Uint32(lockTypeRead)
	}
	e.Uint64(l.client.id)
	e.Opaque([]byte(l.key.owner))
}
