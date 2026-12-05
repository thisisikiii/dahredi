// Copyright (c) Tailscale Inc & AUTHORS
// SPDX-License-Identifier: BSD-3-Clause

package dahredi_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
	"testing"

	"github.com/thisisikiii/dahredi"
	"github.com/thisisikiii/dahredi/internal/testfs"
	"github.com/thisisikiii/dahredi/memfs"
)

func TestFSConformancePutFH(t *testing.T) {
	for _, minor := range []uint32{1, 2} {
		t.Run(fmt.Sprint(minor), func(t *testing.T) {
			fs := memfs.New()
			if err := fs.WriteFile("removed", nil, 0o644); err != nil {
				t.Fatal(err)
			}
			removed := fs.Handle("removed")
			if err := fs.Remove("removed"); err != nil {
				t.Fatal(err)
			}
			c := newSessionClient(t, &dahredi.Server{
				FS: fs,
			}, false)
			c.MinorVersion = minor
			for _, tt := range []struct {
				name string
				fh   dahredi.FileHandle
				want dahredi.Status
			}{
				{"bogus", []byte("abc"), dahredi.ErrBadHandle},
				{"empty", nil, dahredi.ErrBadHandle},
				{"oversized", bytes.Repeat([]byte("a"), dahredi.MaxFileHandleSize+1), dahredi.ErrBadXDR},
				{"removed", removed, dahredi.ErrStale},
				{"root", fs.Handle(""), dahredi.OK},
			} {
				t.Run(tt.name, func(t *testing.T) {
					b, slot := c.Seq()
					b.Op(dahredi.OpPutFH).Opaque(tt.fh)
					r, err := c.DoSeq(b, slot)
					if err != nil {
						t.Fatal(err)
					}
					expect(t, r, dahredi.OpPutFH, tt.want)
				})
			}
		})
	}
}

// putfhConformanceFS uses handles that do not have the nodefs format.
type putfhConformanceFS struct {
	dahredi.FS
	err       error
	attrWants []dahredi.AttrMask
}

func (fs *putfhConformanceFS) GetAttr(r *dahredi.Request, fh dahredi.FileHandle, want dahredi.AttrMask) (*dahredi.Attrs, error) {
	fs.attrWants = append(fs.attrWants, want)
	if fs.err != nil {
		return nil, fs.err
	}
	return &dahredi.Attrs{
		Type: dahredi.TypeDir,
	}, nil
}

func TestFSConformanceOpaqueHandles(t *testing.T) {
	type errorCase struct {
		name    string
		err     error
		want    dahredi.Status
		wantLog bool
	}
	cases := []errorCase{
		{"OK", nil, dahredi.OK, false},
		{"permission", fs.ErrPermission, dahredi.ErrServerFault, true},
		{"errno_io", syscall.EIO, dahredi.ErrServerFault, true},
		{"errno_stale", syscall.ESTALE, dahredi.ErrStale, false},
		{"errno_delay", syscall.EAGAIN, dahredi.ErrDelay, false},
		{"canceled", context.Canceled, dahredi.ErrDelay, false},
		{"deadline", context.DeadlineExceeded, dahredi.ErrDelay, false},
		{"unknown", errors.New("backend failure"), dahredi.ErrServerFault, true},
	}
	for _, tt := range []struct {
		st   dahredi.Status
		want dahredi.Status
	}{
		{dahredi.ErrBadHandle, dahredi.ErrBadHandle},
		{dahredi.ErrStale, dahredi.ErrStale},
		{dahredi.ErrDelay, dahredi.ErrDelay},
		{dahredi.ErrMoved, dahredi.ErrMoved},
		{dahredi.ErrWrongSec, dahredi.ErrWrongSec},
		{dahredi.ErrServerFault, dahredi.ErrServerFault},
		{dahredi.ErrBadXDR, dahredi.ErrServerFault},
		{dahredi.ErrAccess, dahredi.ErrServerFault},
		{dahredi.ErrIO, dahredi.ErrServerFault},
		{dahredi.ErrPerm, dahredi.ErrServerFault},
		{dahredi.ErrNotSupp, dahredi.ErrServerFault},
		{dahredi.ErrNoEnt, dahredi.ErrServerFault},
		{dahredi.ErrInval, dahredi.ErrServerFault},
		{dahredi.ErrBadSession, dahredi.ErrServerFault},
		{dahredi.ErrDeadSession, dahredi.ErrServerFault},
		{dahredi.Status(0xffffffff), dahredi.ErrServerFault},
	} {
		cases = append(cases, errorCase{
			name:    tt.st.String(),
			err:     fmt.Errorf("backend: %w", tt.st),
			want:    tt.want,
			wantLog: tt.st != tt.want,
		})
	}
	for _, minor := range []uint32{1, 2} {
		for _, tt := range cases {
			t.Run(fmt.Sprintf("%d/%s", minor, tt.name), func(t *testing.T) {
				fs := &putfhConformanceFS{
					FS:  testfs.New(),
					err: tt.err,
				}
				logs := make(chan string, 1)
				c := newSessionClient(t, &dahredi.Server{
					FS: fs,
					Logf: func(format string, args ...any) {
						msg := fmt.Sprintf(format, args...)
						if strings.Contains(msg, "PUTFH") {
							logs <- msg
						}
					},
				}, false)
				c.MinorVersion = minor
				b, slot := c.Seq()
				b.Op(dahredi.OpPutFH).Opaque([]byte("abc"))
				b.Op(dahredi.OpGetFH)
				r, err := c.DoSeq(b, slot)
				if err != nil {
					t.Fatal(err)
				}
				expect(t, r, dahredi.OpPutFH, tt.want)
				if tt.want == dahredi.OK {
					must(t, r, dahredi.OpGetFH)
					if got := r.D.Opaque(dahredi.MaxFileHandleSize); !bytes.Equal(got, []byte("abc")) {
						t.Fatalf("GETFH = %q", got)
					}
				} else if r.Status != tt.want || r.NumRes != 2 {
					t.Fatalf("failed PUTFH: status=%v numres=%d; want %v and 2", r.Status, r.NumRes, tt.want)
				}
				if tt.wantLog {
					select {
					case msg := <-logs:
						if !strings.Contains(msg, tt.err.Error()) || !strings.Contains(msg, "SERVERFAULT") {
							t.Fatalf("incomplete PUTFH diagnostic: %s", msg)
						}
					default:
						t.Error("missing PUTFH diagnostic for unsupported backend status")
					}
				}
			})
		}
	}
}

func TestFSConformancePutFHAttrCache(t *testing.T) {
	fs := &putfhConformanceFS{
		FS: testfs.New(),
	}
	c := newSessionClient(t, &dahredi.Server{
		FS: fs,
	}, false)
	b, slot := c.Seq()
	b.Op(dahredi.OpPutFH).Opaque([]byte("abc"))
	encodeBitmap(b.Op(dahredi.OpGetAttr), dahredi.AttrType)
	encodeBitmap(b.Op(dahredi.OpGetAttr), dahredi.AttrSpaceUsed)
	r, err := c.DoSeq(b, slot)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != dahredi.OK {
		t.Fatal(r.Status)
	}
	if len(fs.attrWants) != 2 {
		t.Fatalf("GetAttr calls = %d; want 2", len(fs.attrWants))
	}
	space := dahredi.MakeAttrMask(dahredi.AttrSpaceUsed)
	if fs.attrWants[0].ContainsAll(space) || !fs.attrWants[1].ContainsAll(space) {
		t.Fatal("PUTFH attributes must not hide attributes that were not requested")
	}
}
