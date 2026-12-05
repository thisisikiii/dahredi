// Copyright (c) Tailscale Inc & AUTHORS
// SPDX-License-Identifier: BSD-3-Clause

package dahredi_test

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/thisisikiii/dahredi"
	"github.com/thisisikiii/dahredi/internal/testfs"
	"github.com/thisisikiii/dahredi/memfs"
)

// lookuppConformanceFS uses handles that do not have the nodefs format.
type lookuppConformanceFS struct {
	dahredi.FS
	typ         dahredi.FileType
	parentCalls int
}

func (fs *lookuppConformanceFS) GetAttr(r *dahredi.Request, fh dahredi.FileHandle, want dahredi.AttrMask) (*dahredi.Attrs, error) {
	return &dahredi.Attrs{
		Type: fs.typ,
	}, nil
}

func (fs *lookuppConformanceFS) LookupParent(r *dahredi.Request, fh dahredi.FileHandle) (dahredi.FileHandle, error) {
	fs.parentCalls++
	return fs.Root(r)
}

func TestFSConformanceLookupp(t *testing.T) {
	for _, minor := range []uint32{1, 2} {
		for _, tt := range []struct {
			typ  dahredi.FileType
			want dahredi.Status
		}{
			{dahredi.TypeSymlink, dahredi.ErrSymlink},
			{dahredi.TypeReg, dahredi.ErrNotDir},
			{dahredi.TypeFIFO, dahredi.ErrNotDir},
			{dahredi.TypeDir, dahredi.OK},
			{dahredi.TypeAttrDir, dahredi.OK},
		} {
			t.Run(fmt.Sprintf("%d/%v", minor, tt.typ), func(t *testing.T) {
				fs := &lookuppConformanceFS{
					FS:  testfs.New(),
					typ: tt.typ,
				}
				c := newSessionClient(t, &dahredi.Server{
					FS: fs,
				}, false)
				c.MinorVersion = minor
				b, slot := c.Seq()
				b.Op(dahredi.OpPutFH).Opaque([]byte("abc"))
				b.Op(dahredi.OpLookupp)
				r, err := c.DoSeq(b, slot)
				if err != nil {
					t.Fatal(err)
				}
				must(t, r, dahredi.OpPutFH)
				expect(t, r, dahredi.OpLookupp, tt.want)
				if tt.want != dahredi.OK && fs.parentCalls != 0 {
					t.Error("LookupParent called for a non-directory")
				}
			})
		}
	}
}

func TestFSConformanceLookuppNodeTree(t *testing.T) {
	fs := memfs.New()
	if err := fs.WriteFile("dir/file", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fs.Symlink("dir", "link"); err != nil {
		t.Fatal(err)
	}
	c := newSessionClient(t, &dahredi.Server{
		FS: fs,
	}, false)
	for _, tt := range []struct {
		path string
		want dahredi.Status
	}{
		{"link", dahredi.ErrSymlink},
		{"dir/file", dahredi.ErrNotDir},
		{"dir", dahredi.OK},
		{"", dahredi.ErrNoEnt},
	} {
		t.Run(tt.path, func(t *testing.T) {
			b, slot := c.Seq()
			b.Op(dahredi.OpPutFH).Opaque(fs.Handle(tt.path))
			b.Op(dahredi.OpLookupp)
			b.Op(dahredi.OpGetFH)
			r, err := c.DoSeq(b, slot)
			if err != nil {
				t.Fatal(err)
			}
			must(t, r, dahredi.OpPutFH)
			expect(t, r, dahredi.OpLookupp, tt.want)
			if tt.want == dahredi.OK {
				must(t, r, dahredi.OpGetFH)
				if got := r.D.Opaque(dahredi.MaxFileHandleSize); !bytes.Equal(got, fs.Handle("")) {
					t.Fatalf("parent = %x; want root", got)
				}
			}
		})
	}
	b, slot := c.Seq()
	b.Op(dahredi.OpLookupp)
	r, err := c.DoSeq(b, slot)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, r, dahredi.OpLookupp, dahredi.ErrNoFileHandle)
}
