// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package hub

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/thisisikiii/dahredi/internal/agent"
)

// maxDirty caps how long steady writing can delay a sync on write.
const maxDirty = time.Minute

// watched is what watch knows about one share.
type watched struct {
	primary string
	start   int64     // the primary's start time, from /v1/changes
	n       uint64    // the share's write counter at the last poll
	dirty   time.Time // first unsynced write seen, zero when clean
	busy    atomic.Bool
}

// watch syncs a share soon after its primary reports writes, on top of the
// scheduled passes. Every poll it reads each primary's write counters; a
// share with new writes syncs once a poll passes without more writes, or
// after maxDirty of steady writing. A node that does not answer (or is
// older than v0.1.6) is skipped; the schedule still covers it.
func (h *Hub) watch(ctx context.Context) {
	seen := map[string]*watched{}
	t := time.NewTicker(h.poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		h.pollWrites(ctx, seen)
	}
}

// pollWrites runs one round of watch.
func (h *Hub) pollWrites(ctx context.Context, seen map[string]*watched) {
	byPrimary := map[*Server][]string{}
	h.mu.Lock()
	for _, sh := range h.st.Shares {
		if p := h.serverLocked(sh.Primary); p != nil && len(sh.Replicas) > 0 {
			byPrimary[p] = append(byPrimary[p], sh.Name)
		}
	}
	h.mu.Unlock()

	now := time.Now()
	live := map[string]bool{}
	for p, names := range byPrimary {
		var ch agent.Changes
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := h.callTimeout(c, p, 0, "GET", "/v1/changes", nil, nil, &ch)
		cancel()
		for _, name := range names {
			live[name] = true
			if err != nil {
				continue
			}
			n := ch.Shares[name]
			w := seen[name]
			if w == nil || w.primary != p.Name {
				// First look, or a new primary: its counter is the baseline.
				seen[name] = &watched{primary: p.Name, start: ch.Start, n: n}
				continue
			}
			changed := w.start != ch.Start || w.n != n
			w.start, w.n = ch.Start, n
			if changed && w.dirty.IsZero() {
				w.dirty = now
			}
			if w.dirty.IsZero() || changed && now.Sub(w.dirty) < maxDirty || w.busy.Load() {
				continue
			}
			w.dirty = time.Time{}
			w.busy.Store(true)
			go func() {
				defer w.busy.Store(false)
				h.syncTo(ctx, name, nil, 6*time.Hour)
			}()
		}
	}
	for name := range seen {
		if !live[name] {
			delete(seen, name)
		}
	}
}
