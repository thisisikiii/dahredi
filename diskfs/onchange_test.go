// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

package diskfs

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thisisikiii/dahredi"
	"golang.org/x/sys/unix"
)

// OnChange names the share of every change, and nothing for the root.
func TestOnChange(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	var got []string
	fsys, err := New(dir, Options{Secret: []byte("0123456789abcdef"), OnChange: func(s string) { got = append(got, s) }})
	if err != nil {
		t.Skip("no file handles here:", err)
	}
	f := fsys.(*FS)
	r := &dahredi.Request{}
	root, _ := f.Root(r)
	s1, _, err := f.Lookup(r, root, "s1")
	if errors.Is(err, unix.EPERM) {
		t.Skip("open_by_handle_at needs root")
	}
	if err != nil {
		t.Fatal(err)
	}
	fh, _, err := f.Create(r, s1, "a.txt", dahredi.TypeReg, "", dahredi.Device{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(r, fh, 0, []byte("x"), false); err != nil {
		t.Fatal(err)
	}
	if err := f.Rename(r, s1, "a.txt", s1, "b.txt"); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove(r, s1, "b.txt"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Create(r, root, "s2", dahredi.TypeDir, "", dahredi.Device{}, nil); err != nil {
		t.Fatal(err)
	}
	// create, write, rename (from and to), remove; the new share s2 is not a change in a share
	if want := []string{"s1", "s1", "s1", "s1", "s1"}; !slices.Equal(got, want) {
		t.Fatalf("OnChange got %q, want %q", got, want)
	}
}
