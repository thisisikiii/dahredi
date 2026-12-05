// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package dahredi

import "testing"

func TestCutRange(t *testing.T) {
	rs := []lockRange{{0, 100, true}}
	rs = cutRange(rs, 10, 20)
	if len(rs) != 2 || rs[0] != (lockRange{0, 10, true}) || rs[1] != (lockRange{20, 100, true}) {
		t.Fatalf("split: %v", rs)
	}
	rs = cutRange(rs, 0, ^uint64(0))
	if len(rs) != 0 {
		t.Fatalf("unlock all: %v", rs)
	}
}

func TestLockConflict(t *testing.T) {
	m := &stateManager{lockers: map[string]map[*lockState]bool{}}
	a := &lockState{client: &client{id: 1}, key: lockKey{owner: "a", fh: "f"}}
	m.addLockRangeLocked(a, 0, 10, false)
	if c, _ := m.lockConflictLocked("f", 2, "b", 5, 6, false); c != nil {
		t.Fatal("read locks must not conflict")
	}
	if c, _ := m.lockConflictLocked("f", 2, "b", 5, 6, true); c != a {
		t.Fatal("write over read must conflict")
	}
	if c, _ := m.lockConflictLocked("f", 1, "a", 5, 6, true); c != nil {
		t.Fatal("own lock must not conflict")
	}
	if c, _ := m.lockConflictLocked("f", 2, "b", 10, lockEnd(10, ^uint64(0)), true); c != nil {
		t.Fatal("adjacent range must not conflict")
	}
	m.dropLocksLocked(a)
	if len(m.lockers) != 0 {
		t.Fatal("drop left state")
	}
}
