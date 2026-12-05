// Copyright (c) Tailscale Inc & AUTHORS
// SPDX-License-Identifier: BSD-3-Clause

package dahredi_test

import (
	"fmt"
	"testing"

	"github.com/thisisikiii/dahredi"
	"github.com/thisisikiii/dahredi/internal/nfs4client"
	"github.com/thisisikiii/dahredi/internal/testfs"
)

func lifecycleClient(t *testing.T, back bool) *nfs4client.Client {
	t.Helper()
	return newSessionClient(t, &dahredi.Server{
		FS: testfs.New(),
	}, back)
}

func lifecycleDo(t *testing.T, c *nfs4client.Client, b *nfs4client.Compound) *nfs4client.Result {
	t.Helper()
	r, err := c.Do(b)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func lifecycleDestroy(t *testing.T, c *nfs4client.Client, sid [16]byte, want dahredi.Status) {
	t.Helper()
	var b nfs4client.Compound
	b.Op(dahredi.OpDestroySession).FixedOpaque(sid[:])
	expect(t, lifecycleDo(t, c, &b), dahredi.OpDestroySession, want)
}

func lifecycleSequence(c *nfs4client.Client, seq uint32) *nfs4client.Compound {
	var b nfs4client.Compound
	e := b.Op(dahredi.OpSequence)
	e.FixedOpaque(c.SessionID[:])
	e.Uint32(seq)
	e.Uint32(0)
	e.Uint32(0)
	e.Bool(true)
	return &b
}

func lifecycleBind(t *testing.T, c *nfs4client.Client, sid [16]byte, dir uint32, want dahredi.Status, replyDir uint32) {
	t.Helper()
	var b nfs4client.Compound
	e := b.Op(dahredi.OpBindConnToSession)
	e.FixedOpaque(sid[:])
	e.Uint32(dir)
	e.Bool(false)
	r := lifecycleDo(t, c, &b)
	expect(t, r, dahredi.OpBindConnToSession, want)
	if want == dahredi.OK {
		r.D.FixedOpaque(16)
		if got := r.D.Uint32(); got != replyDir {
			t.Fatalf("binding direction = %d; want %d", got, replyDir)
		}
	}
}

func TestSessionLifecycleUnboundDestroy(t *testing.T) {
	c := lifecycleClient(t, false)
	rogue := dialTestServer(t, c.RemoteAddr())
	rogue.SessionID = c.SessionID
	lifecycleDestroy(t, rogue, c.SessionID, dahredi.ErrConnNotBoundToSession)
	must(t, lifecycleDo(t, rogue, lifecycleSequence(rogue, 1)), dahredi.OpSequence)
	lifecycleDestroy(t, rogue, c.SessionID, dahredi.OK)
	lifecycleDestroy(t, c, c.SessionID, dahredi.ErrBadSession)
}

func TestSessionLifecycleCurrentDestroyPosition(t *testing.T) {
	c := lifecycleClient(t, false)
	b := lifecycleSequence(c, 1)
	b.Op(dahredi.OpDestroySession).FixedOpaque(c.SessionID[:])
	b.Op(dahredi.OpPutRootFH)
	r := lifecycleDo(t, c, b)
	must(t, r, dahredi.OpSequence)
	r.D.FixedOpaque(36)
	expect(t, r, dahredi.OpDestroySession, dahredi.ErrNotOnlyOp)
	// The rejected operation must leave the session available.
	b = lifecycleSequence(c, 2)
	b.Op(dahredi.OpPutRootFH)
	b.Op(dahredi.OpDestroySession).FixedOpaque(c.SessionID[:])
	r = lifecycleDo(t, c, b)
	must(t, r, dahredi.OpSequence)
	r.D.FixedOpaque(36)
	must(t, r, dahredi.OpPutRootFH)
	must(t, r, dahredi.OpDestroySession)
}

func TestSessionLifecycleCreateBinding(t *testing.T) {
	c := lifecycleClient(t, false)
	lifecycleDestroy(t, c, c.SessionID, dahredi.OK)
}

func TestSessionLifecycleOtherSession(t *testing.T) {
	for _, sameClient := range []bool{false, true} {
		t.Run(fmt.Sprintf("same-client-%v", sameClient), func(t *testing.T) {
			c := lifecycleClient(t, false)
			other := dialTestServer(t, c.RemoteAddr())
			if sameClient {
				other.ClientID = c.ClientID
				if err := other.CreateSession(2, 4, false); err != nil {
					t.Fatal(err)
				}
			} else if err := other.Setup(t.Name()+"-other", false); err != nil {
				t.Fatal(err)
			}
			b := lifecycleSequence(c, 1)
			b.Op(dahredi.OpDestroySession).FixedOpaque(other.SessionID[:])
			r := lifecycleDo(t, c, b)
			must(t, r, dahredi.OpSequence)
			r.D.FixedOpaque(36)
			expect(t, r, dahredi.OpDestroySession, dahredi.ErrConnNotBoundToSession)
			lifecycleBind(t, c, other.SessionID, 1, dahredi.OK, 1)
			b = lifecycleSequence(c, 2)
			b.Op(dahredi.OpDestroySession).FixedOpaque(other.SessionID[:])
			b.Op(dahredi.OpPutRootFH)
			r = lifecycleDo(t, c, b)
			must(t, r, dahredi.OpSequence)
			r.D.FixedOpaque(36)
			must(t, r, dahredi.OpDestroySession)
			must(t, r, dahredi.OpPutRootFH)
			lifecycleDestroy(t, other, other.SessionID, dahredi.ErrBadSession)
		})
	}
}

func TestSessionLifecycleBindingDirections(t *testing.T) {
	for _, back := range []bool{false, true} {
		for _, dir := range []uint32{1, 2, 3, 7, 0} {
			t.Run(fmt.Sprintf("back-%v-dir-%d", back, dir), func(t *testing.T) {
				c := lifecycleClient(t, back)
				other := dialTestServer(t, c.RemoteAddr())
				want, reply := dahredi.OK, dir
				switch dir {
				case 0:
					want = dahredi.ErrInval
				case 2:
					if !back {
						want = dahredi.ErrInval
					}
				case 3, 7:
					reply = 3
					if !back {
						if dir == 7 {
							want = dahredi.ErrInval
						} else {
							reply = 1
						}
					}
				}
				lifecycleBind(t, other, c.SessionID, dir, want, reply)
				if want == dahredi.OK {
					lifecycleBind(t, other, c.SessionID, dir, want, reply)
					lifecycleDestroy(t, other, c.SessionID, dahredi.OK)
				} else {
					lifecycleDestroy(t, other, c.SessionID, dahredi.ErrConnNotBoundToSession)
				}
			})
		}
	}
}

func TestSessionLifecycleReplayBinding(t *testing.T) {
	c := lifecycleClient(t, false)
	must(t, lifecycleDo(t, c, lifecycleSequence(c, 1)), dahredi.OpSequence)
	c.Close()
	reconnected := dialTestServer(t, c.RemoteAddr())
	reconnected.SessionID = c.SessionID
	// A cached SEQUENCE reply must also associate the new connection.
	must(t, lifecycleDo(t, reconnected, lifecycleSequence(reconnected, 1)), dahredi.OpSequence)
	lifecycleDestroy(t, reconnected, c.SessionID, dahredi.OK)
}

func TestSessionLifecycleCreateReplayBinding(t *testing.T) {
	for _, back := range []bool{false, true} {
		t.Run(fmt.Sprintf("back-%v", back), func(t *testing.T) {
			c := lifecycleClient(t, back)
			c.Close()
			reconnected := dialTestServer(t, c.RemoteAddr())
			reconnected.ClientID = c.ClientID
			if err := reconnected.CreateSession(1, 8, back); err != nil {
				t.Fatal(err)
			}
			if reconnected.SessionID != c.SessionID {
				t.Fatal("CREATE_SESSION retry returned a different session")
			}
			if back {
				r := lifecycleDo(t, reconnected, lifecycleSequence(reconnected, 1))
				must(t, r, dahredi.OpSequence)
				r.D.FixedOpaque(32)
				if flags := r.D.Uint32(); flags&0x200 != 0 {
					t.Fatalf("CREATE_SESSION retry did not bind the backchannel: flags %#x", flags)
				}
			}
			lifecycleDestroy(t, reconnected, c.SessionID, dahredi.OK)
		})
	}
}

func TestSessionLifecycleDestroyOnlyOp(t *testing.T) {
	c := lifecycleClient(t, false)
	var b nfs4client.Compound
	b.Op(dahredi.OpDestroySession).FixedOpaque(c.SessionID[:])
	b.Op(dahredi.OpPutRootFH)
	expect(t, lifecycleDo(t, c, &b), dahredi.OpDestroySession, dahredi.ErrNotOnlyOp)
	lifecycleDestroy(t, c, c.SessionID, dahredi.OK)
}

func TestSessionLifecycleBindOnlyOp(t *testing.T) {
	c := lifecycleClient(t, true)
	b := lifecycleSequence(c, 1)
	e := b.Op(dahredi.OpBindConnToSession)
	e.FixedOpaque(c.SessionID[:])
	e.Uint32(3)
	e.Bool(false)
	r := lifecycleDo(t, c, b)
	must(t, r, dahredi.OpSequence)
	r.D.FixedOpaque(36)
	expect(t, r, dahredi.OpBindConnToSession, dahredi.ErrNotOnlyOp)
}
