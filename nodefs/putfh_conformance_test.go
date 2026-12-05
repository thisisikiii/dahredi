// Copyright (c) Tailscale Inc & AUTHORS
// SPDX-License-Identifier: BSD-3-Clause

package nodefs

import (
	"errors"
	"testing"

	"github.com/thisisikiii/dahredi"
)

func TestFSConformanceHandleErrors(t *testing.T) {
	fs := New(dirT{
		tnode: newTree("file").root,
	}, nil)
	for _, h := range []dahredi.FileHandle{
		[]byte("abc"),
		{fmtRoot, 0},
		{fmtPath},
		{fmtPath, 4, 'a'},
		{fmtTable},
		{fmtTable, 0, 0, 0},
	} {
		if _, err := fs.GetAttr(req, h, dahredi.AttrMask{}); !errors.Is(err, dahredi.ErrBadHandle) {
			t.Errorf("GetAttr(%x) = %v; want BADHANDLE", h, err)
		}
	}
	if _, err := fs.GetAttr(req, fs.Handle("missing"), dahredi.AttrMask{}); !errors.Is(err, dahredi.ErrStale) {
		t.Errorf("missing path = %v; want STALE", err)
	}
	unknownTable := fs.encodeTable(123)
	if _, err := fs.GetAttr(req, unknownTable, dahredi.AttrMask{}); !errors.Is(err, dahredi.ErrStale) {
		t.Errorf("unknown table ID = %v; want STALE", err)
	}
}
