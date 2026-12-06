// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
)

// FSOp is a file operation inside one share: copy, move or mkdir.
type FSOp struct {
	Share string `json:"share"`
	Op    string `json:"op"`
	From  string `json:"from,omitempty"`
	To    string `json:"to"`
}

// fsop runs one FSOp. Copy and move refuse to overwrite: the target must
// not exist, so a paste never replaces a file by accident.
func (a *Agent) fsop(w http.ResponseWriter, r *http.Request) {
	var op FSOp
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&op); err != nil {
		httpErr(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}
	rt, err := a.openShare(op.Share)
	if err != nil {
		httpErr(w, err)
		return
	}
	defer rt.Close()
	from, to := relPath(op.From), relPath(op.To)
	if to == "." {
		httpErr(w, fmt.Errorf("%w: target is the share root", errBadRequest))
		return
	}
	switch op.Op {
	case "mkdir":
		err = rt.MkdirAll(to, 0o777)
	case "copy", "move":
		switch {
		case from == ".":
			err = fmt.Errorf("%w: source is the share root", errBadRequest)
		case to == from || strings.HasPrefix(to, from+"/"):
			err = fmt.Errorf("%w: cannot %s %s into itself", errBadRequest, op.Op, from)
		default:
			if _, err = rt.Lstat(to); err == nil {
				err = fmt.Errorf("%s: %w", to, fs.ErrExist)
				break
			}
			if dir := path.Dir(to); dir != "." {
				if err = rt.MkdirAll(dir, 0o777); err != nil {
					break
				}
			}
			if op.Op == "move" {
				err = rt.Rename(from, to)
			} else {
				err = copyTree(rt, from, to)
			}
		}
	default:
		err = fmt.Errorf("%w: unknown op %q", errBadRequest, op.Op)
	}
	if err != nil {
		httpErr(w, err)
		return
	}
	a.Changed(op.Share)
	writeJSON(w, map[string]string{"path": to})
}

// copyTree copies a file, symlink or directory tree inside the share,
// keeping permission bits and modification times.
func copyTree(rt *os.Root, from, to string) error {
	return fs.WalkDir(rt.FS(), from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(p, ".dahredi-tmp") {
			return nil
		}
		dst := to + strings.TrimPrefix(p, from)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch t := info.Mode(); {
		case t.IsDir():
			if err := rt.Mkdir(dst, t.Perm()|0o700); err != nil {
				return err
			}
		case t&fs.ModeSymlink != 0:
			l, err := rt.Readlink(p)
			if err != nil {
				return err
			}
			return rt.Symlink(l, dst)
		case t.IsRegular():
			if err := copyFile(rt, p, dst, t.Perm()); err != nil {
				return err
			}
		default:
			return nil // sockets, FIFOs, devices
		}
		return rt.Chtimes(dst, info.ModTime(), info.ModTime())
	})
}

func copyFile(rt *os.Root, from, to string, mode fs.FileMode) error {
	src, err := rt.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := rt.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = rt.Chmod(to, mode)
	}
	return err
}
