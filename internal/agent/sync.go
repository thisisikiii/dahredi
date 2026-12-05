// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"sync"
	"time"
)

// SyncRequest asks a replica node to mirror a share from its primary.
type SyncRequest struct {
	Share  string `json:"share"`
	Source string `json:"source"` // primary agent base URL, http://ip:7049
	Token  string `json:"token"`  // primary agent token
}

// SyncResult reports one mirror pass.
type SyncResult struct {
	Copied  int    `json:"copied"`
	Bytes   int64  `json:"bytes"`
	Deleted int    `json:"deleted"`
	Kept    int    `json:"kept"`
	Failed  int    `json:"failed"`
	Err     string `json:"err,omitempty"` // first per-file error
	Millis  int64  `json:"ms"`
}

// sync mirrors a share from the primary into this node: changed files are
// downloaded whole, and entries the primary no longer has are deleted.
// It runs synchronously; the hub calls it in the background.
func (a *Agent) sync(w http.ResponseWriter, r *http.Request) {
	var req SyncRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !ShareName.MatchString(req.Share) || req.Source == "" {
		httpErr(w, fmt.Errorf("%w: bad sync request", errBadRequest))
		return
	}
	a.mu.Lock()
	if a.syncing[req.Share] {
		a.mu.Unlock()
		http.Error(w, "sync already running", http.StatusConflict)
		return
	}
	a.syncing[req.Share] = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.syncing, req.Share)
		a.mu.Unlock()
	}()

	res, err := a.mirror(r.Context(), req)
	if err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, res)
}

type source struct {
	base, token, share string
	hc                 *http.Client
}

func (s *source) get(ctx context.Context, p string, q url.Values) (*http.Response, error) {
	q.Set("share", s.share)
	req, _ := http.NewRequestWithContext(ctx, "GET", s.base+p+"?"+q.Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, fmt.Errorf("primary %s: %s: %s", p, resp.Status, b)
	}
	return resp, nil
}

func (a *Agent) mirror(ctx context.Context, req SyncRequest) (*SyncResult, error) {
	start := time.Now()
	src := &source{base: req.Source, token: req.Token, share: req.Share, hc: &http.Client{Timeout: 0}}
	resp, err := src.get(ctx, "/v1/manifest", url.Values{})
	if err != nil {
		return nil, err
	}
	var want []MEntry
	err = json.NewDecoder(resp.Body).Decode(&want)
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("primary manifest: %w", err)
	}

	sharePath := path.Join(a.root, req.Share)
	if err := os.MkdirAll(sharePath, 0o777); err != nil {
		return nil, err
	}
	rt, err := os.OpenRoot(sharePath)
	if err != nil {
		return nil, err
	}
	defer rt.Close()
	have, err := buildManifest(rt)
	if err != nil {
		return nil, err
	}
	haveBy := make(map[string]MEntry, len(have))
	for _, e := range have {
		haveBy[e.Path] = e
	}
	wantBy := make(map[string]bool, len(want))
	res := &SyncResult{}

	// Directories and symlinks first, in order (parents before children).
	var files []MEntry
	for _, e := range want {
		if e.Path == "." || e.Path == "" || relPath(e.Path) != e.Path {
			continue // never trust a path that isn't already clean
		}
		wantBy[e.Path] = true
		h, exists := haveBy[e.Path]
		if exists && h.Type != e.Type {
			if err := rt.RemoveAll(e.Path); err != nil {
				return nil, err
			}
			exists = false
		}
		switch e.Type {
		case "d":
			if !exists {
				if err := rt.Mkdir(e.Path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
					return nil, err
				}
			}
			rt.Chmod(e.Path, fs.FileMode(e.Mode&0o777))
			rt.Lchown(e.Path, int(e.UID), int(e.GID))
		case "l":
			if !exists || h.Link != e.Link {
				rt.Remove(e.Path)
				if err := rt.Symlink(e.Link, e.Path); err != nil {
					return nil, err
				}
				res.Copied++
			} else {
				res.Kept++
			}
			rt.Lchown(e.Path, int(e.UID), int(e.GID))
		case "f":
			if exists && h.Size == e.Size && h.MTime == e.MTime {
				res.Kept++
				if h.Mode != e.Mode || h.UID != e.UID || h.GID != e.GID {
					rt.Chmod(e.Path, fs.FileMode(e.Mode&0o777))
					rt.Lchown(e.Path, int(e.UID), int(e.GID))
				}
				continue
			}
			files = append(files, e)
		}
	}

	// Download changed files in parallel: links between sites are slow
	// per request but have bandwidth to spare.
	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
		sem      = make(chan struct{}, 8)
	)
	for _, e := range files {
		wg.Add(1)
		sem <- struct{}{}
		go func(e MEntry) {
			defer wg.Done()
			defer func() { <-sem }()
			n, err := fetchFile(ctx, src, rt, e)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				// A file being written during the copy fails alone; the
				// next pass retries it.
				res.Failed++
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", e.Path, err)
				}
				return
			}
			res.Copied++
			res.Bytes += n
		}(e)
	}
	wg.Wait()
	if firstErr != nil {
		res.Err = firstErr.Error()
	}

	// Delete what the primary no longer has, children before parents.
	for i := len(have) - 1; i >= 0; i-- {
		p := have[i].Path
		if wantBy[p] {
			continue
		}
		if err := rt.RemoveAll(p); err == nil {
			res.Deleted++
		}
	}
	// Directory times last, since adding entries changes them.
	for _, e := range want {
		if e.Type == "d" && wantBy[e.Path] {
			t := time.Unix(0, e.MTime)
			rt.Chtimes(e.Path, t, t)
		}
	}
	res.Millis = time.Since(start).Milliseconds()
	return res, nil
}

// fetchFile downloads one file into a temporary name and renames it into
// place with the primary's mode, owner and modification time.
func fetchFile(ctx context.Context, src *source, rt *os.Root, e MEntry) (int64, error) {
	resp, err := src.get(ctx, "/v1/raw", url.Values{"path": {e.Path}})
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	tmp := path.Join(path.Dir(e.Path), "."+path.Base(e.Path)+".dahredi-tmp")
	f, err := rt.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, resp.Body)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != e.Size {
		err = fmt.Errorf("size changed during copy (%d, want %d); next pass retries", n, e.Size)
	}
	if err == nil {
		rt.Lchown(tmp, int(e.UID), int(e.GID))
		err = rt.Chmod(tmp, fs.FileMode(e.Mode&0o777))
	}
	if err == nil {
		t := time.Unix(0, e.MTime)
		err = rt.Chtimes(tmp, t, t)
	}
	if err == nil {
		err = rt.Rename(tmp, e.Path)
	}
	if err != nil {
		rt.Remove(tmp)
		return 0, err
	}
	return n, nil
}
