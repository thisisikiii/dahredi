// Copyright (c) Tailscale Inc & AUTHORS
// SPDX-License-Identifier: BSD-3-Clause

package nodefs

import (
	"errors"
	"testing"

	"github.com/thisisikiii/dahredi"
)

type conformanceLink struct{}

func (conformanceLink) Attr(*dahredi.Request) (*dahredi.Attrs, error) {
	return &dahredi.Attrs{
		Type: dahredi.TypeSymlink,
	}, nil
}

func (conformanceLink) Readlink(*dahredi.Request) (string, error) { return "target", nil }

func TestFSConformanceLookupParentTypes(t *testing.T) {
	tr := newTree("dir/file")
	fs := New(dirT{
		tnode: tr.root,
	}, nil)
	fs.cachePut("link", conformanceLink{})
	for _, tt := range []struct {
		path string
		want dahredi.Status
	}{
		{"dir/file", dahredi.ErrNotDir},
		{"link", dahredi.ErrSymlink},
		{"missing", dahredi.ErrStale},
	} {
		if _, err := fs.LookupParent(req, fs.Handle(tt.path)); !errors.Is(err, tt.want) {
			t.Errorf("LookupParent(%q) = %v; want %v", tt.path, err, tt.want)
		}
	}
}
