// Copyright (c) Tailscale Inc & AUTHORS
// SPDX-License-Identifier: BSD-3-Clause

package dahredi_test

import (
	"fmt"
	"testing"

	"github.com/thisisikiii/dahredi"
	"github.com/thisisikiii/dahredi/internal/testfs"
	"github.com/thisisikiii/dahredi/internal/xdr"
)

func TestFSConformanceCompoundTag(t *testing.T) {
	c := newTestServer(t, &dahredi.Server{
		FS: testfs.New(),
	})
	for _, minor := range []uint32{1, 2} {
		for _, tt := range []struct {
			tag  string
			want dahredi.Status
		}{
			{"\xc0\xc1", dahredi.ErrInval},
			{"\x80", dahredi.ErrInval},
			{"\xe2\x82", dahredi.ErrInval},
			{"\xed\xa0\x80", dahredi.ErrInval},
			{"\xf4\x90\x80\x80", dahredi.ErrInval},
			{"", dahredi.OK},
			{"tag test", dahredi.OK},
			{"世界\x00/", dahredi.OK},
			{"\ufffd", dahredi.OK},
		} {
			t.Run(fmt.Sprintf("%d/%x", minor, tt.tag), func(t *testing.T) {
				var e xdr.Encoder
				e.String(tt.tag)
				e.Uint32(minor)
				e.Uint32(0)
				res, err := c.Call(1, e.Bytes())
				if err != nil {
					t.Fatal(err)
				}
				d := xdr.NewDecoder(res)
				st := dahredi.Status(d.Uint32())
				tag := d.String(1024)
				nres := d.Uint32()
				if st != tt.want || tag != tt.tag || nres != 0 || d.Err() != nil {
					t.Fatalf("status=%v tag=%x nres=%d err=%v; want %v", st, tag, nres, d.Err(), tt.want)
				}
			})
		}
	}
}
