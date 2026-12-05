// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package hub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/thisisikiii/dahredi/internal/version"
)

// The MCP endpoint speaks Streamable HTTP with plain JSON responses (no
// SSE stream): every request gets one JSON-RPC reply.

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	run         func(ctx context.Context, h *Hub, a args) (string, error)
}

type args map[string]any

func (a args) str(k string) string {
	s, _ := a[k].(string)
	return s
}

func (a args) bool(k string) bool {
	b, _ := a[k].(bool)
	return b
}

func schema(required []string, props map[string]string) map[string]any {
	p := map[string]any{}
	for k, d := range props {
		typ := "string"
		if strings.HasPrefix(d, "(bool) ") {
			typ, d = "boolean", strings.TrimPrefix(d, "(bool) ")
		}
		p[k] = map[string]any{"type": typ, "description": d}
	}
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": p, "required": required}
}

func asJSON(v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	return string(b), err
}

const maxMCPRead = 1 << 20

var tools = []tool{
	{
		Name:        "list_servers",
		Description: "List Dahredi storage servers with their site, tailnet address, health, free space and share count.",
		InputSchema: schema(nil, nil),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			return asJSON(h.listServers(ctx))
		},
	},
	{
		Name:        "list_shares",
		Description: "List shares: primary server and site, replicas and their last sync, usage, and ready-to-use mount commands (mount, fstab, docker volume, compose).",
		InputSchema: schema(nil, nil),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			return asJSON(h.listShares(ctx))
		},
	},
	{
		Name:        "create_share",
		Description: "Create a share on the chosen server. Pick a server in the same site as the apps that will use it. Optionally name one or more replica servers, ideally in other sites, for async copies.",
		InputSchema: schema([]string{"name", "server"}, map[string]string{
			"name":     "share name: lowercase letters, digits and dashes, up to 40 chars",
			"server":   "server that stores the share (see list_servers)",
			"replica":  "optional replica server, ideally in another site",
			"replicas": "optional comma-separated replica servers, for copies on more than one node",
		}),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			sh, err := h.createShare(ctx, a.str("name"), a.str("server"), append(strings.Split(a.str("replicas"), ","), a.str("replica")))
			if err != nil {
				return "", err
			}
			return asJSON(sh)
		},
	},
	{
		Name:        "add_replica",
		Description: "Add a replica server to a share (a share can have several). The new replica gets a first sync right away.",
		InputSchema: schema([]string{"share", "replica"}, map[string]string{"share": "share name", "replica": "server to copy the share to"}),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			if err := h.addReplica(ctx, a.str("share"), a.str("replica")); err != nil {
				return "", err
			}
			return "ok", nil
		},
	},
	{
		Name:        "remove_replica",
		Description: "Stop copying a share to one replica server. The copy on that server stays on disk.",
		InputSchema: schema([]string{"share", "replica"}, map[string]string{"share": "share name", "replica": "replica server to drop"}),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			if err := h.removeReplica(ctx, a.str("share"), a.str("replica")); err != nil {
				return "", err
			}
			return "ok", nil
		},
	},
	{
		Name:        "set_replica",
		Description: "Add a replica server to a share, or stop all replication with an empty replica. Kept for older clients; prefer add_replica and remove_replica.",
		InputSchema: schema([]string{"share"}, map[string]string{"share": "share name", "replica": "replica server to add, or empty to stop replicating"}),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			var err error
			if r := a.str("replica"); r != "" {
				err = h.addReplica(ctx, a.str("share"), r)
			} else {
				err = h.setReplicas(ctx, a.str("share"), nil)
			}
			if err != nil {
				return "", err
			}
			return "ok", nil
		},
	},
	{
		Name:        "sync_share",
		Description: "Copy a share's changes to all its replicas now and return the summed result.",
		InputSchema: schema([]string{"share"}, map[string]string{"share": "share name"}),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			st, err := h.syncShare(ctx, a.str("share"))
			if err != nil && st == nil {
				return "", err
			}
			return asJSON(st)
		},
	},
	{
		Name:        "promote_replica",
		Description: "Fail a share over to one of its replicas: that replica becomes the primary and the old primary becomes a replica. If the old primary is still up, a final sync to the chosen replica runs first. Clients must remount from the new server.",
		InputSchema: schema([]string{"share"}, map[string]string{"share": "share name", "replica": "replica to promote (default: the first replica)"}),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			sh, err := h.promote(ctx, a.str("share"), a.str("replica"))
			if err != nil {
				return "", err
			}
			return asJSON(sh)
		},
	},
	{
		Name:        "delete_share",
		Description: "Delete a share and ALL its data on the primary and every replica. Irreversible. Requires confirm equal to the share name.",
		InputSchema: schema([]string{"share", "confirm"}, map[string]string{"share": "share name", "confirm": "type the share name again"}),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			if a.str("confirm") != a.str("share") {
				return "", bad("confirm must equal the share name")
			}
			return "deleted", h.deleteShare(ctx, a.str("share"))
		},
	},
	{
		Name:        "list_files",
		Description: "List a directory in a share.",
		InputSchema: schema([]string{"share"}, map[string]string{"share": "share name", "path": "directory path in the share (default /)"}),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			p, err := h.primaryOf(a.str("share"))
			if err != nil {
				return "", err
			}
			var out any
			err = h.call(ctx, p, "GET", "/v1/ls", url.Values{"share": {a.str("share")}, "path": {a.str("path")}}, nil, &out)
			if err != nil {
				return "", err
			}
			return asJSON(out)
		},
	},
	{
		Name:        "read_file",
		Description: "Read a file from a share (up to 1 MiB). Text comes back as is; binary files come back base64-encoded.",
		InputSchema: schema([]string{"share", "path"}, map[string]string{"share": "share name", "path": "file path in the share"}),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			p, err := h.primaryOf(a.str("share"))
			if err != nil {
				return "", err
			}
			resp, err := h.raw(ctx, p, time.Minute, "GET", "/v1/raw", url.Values{"share": {a.str("share")}, "path": {a.str("path")}}, nil)
			if err != nil {
				return "", err
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(io.LimitReader(resp.Body, maxMCPRead+1))
			if err != nil {
				return "", err
			}
			if len(b) > maxMCPRead {
				return "", bad("file is larger than 1 MiB; mount the share to read it")
			}
			if utf8.Valid(b) {
				return string(b), nil
			}
			return "base64:" + base64.StdEncoding.EncodeToString(b), nil
		},
	},
	{
		Name:        "write_file",
		Description: "Write a file in a share, creating parent directories. Replaces the file atomically unless append is true.",
		InputSchema: schema([]string{"share", "path", "content"}, map[string]string{
			"share":   "share name",
			"path":    "file path in the share",
			"content": "file content (text, or base64 when base64 is true)",
			"base64":  "(bool) content is base64-encoded binary",
			"append":  "(bool) append instead of replacing",
		}),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			p, err := h.primaryOf(a.str("share"))
			if err != nil {
				return "", err
			}
			data := []byte(a.str("content"))
			if a.bool("base64") {
				if data, err = base64.StdEncoding.DecodeString(a.str("content")); err != nil {
					return "", bad("content is not valid base64")
				}
			}
			q := url.Values{"share": {a.str("share")}, "path": {a.str("path")}}
			if a.bool("append") {
				q.Set("append", "1")
			}
			resp, err := h.raw(ctx, p, 5*time.Minute, "PUT", "/v1/raw", q, bytes.NewReader(data))
			if err != nil {
				return "", err
			}
			resp.Body.Close()
			return fmt.Sprintf("wrote %d bytes to %s:/%s", len(data), a.str("share"), strings.TrimPrefix(a.str("path"), "/")), nil
		},
	},
	{
		Name:        "delete_file",
		Description: "Delete a file or empty directory in a share (recursive deletes a whole directory tree).",
		InputSchema: schema([]string{"share", "path"}, map[string]string{"share": "share name", "path": "path in the share", "recursive": "(bool) delete a directory and everything in it"}),
		run: func(ctx context.Context, h *Hub, a args) (string, error) {
			p, err := h.primaryOf(a.str("share"))
			if err != nil {
				return "", err
			}
			q := url.Values{"share": {a.str("share")}, "path": {a.str("path")}}
			if a.bool("recursive") {
				q.Set("recursive", "1")
			}
			resp, err := h.raw(ctx, p, time.Minute, "DELETE", "/v1/raw", q, nil)
			if err != nil {
				return "", err
			}
			resp.Body.Close()
			return "deleted", nil
		},
	},
}

func (h *Hub) mcp(w http.ResponseWriter, r *http.Request) {
	var req rpcReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&req); err != nil {
		writeRPC(w, nil, nil, &rpcErr{-32700, "parse error"})
		return
	}
	if len(req.ID) == 0 { // a notification
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		pv := p.ProtocolVersion
		if pv == "" {
			pv = "2025-06-18"
		}
		writeRPC(w, req.ID, map[string]any{
			"protocolVersion": pv,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "dahredi", "version": version.Version},
			"instructions": "Dahredi is NFS storage spread over several sites. Shares live on one server (pick one in the same site as the apps using it) " +
				"and may have async replicas on other nodes. Use list_servers and list_shares first. Mount commands are in list_shares.",
		}, nil)
	case "ping":
		writeRPC(w, req.ID, map[string]any{}, nil)
	case "tools/list":
		writeRPC(w, req.ID, map[string]any{"tools": tools}, nil)
	case "tools/call":
		var p struct {
			Name      string `json:"name"`
			Arguments args   `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			writeRPC(w, req.ID, nil, &rpcErr{-32602, "bad params"})
			return
		}
		for _, t := range tools {
			if t.Name != p.Name {
				continue
			}
			if p.Arguments == nil {
				p.Arguments = args{}
			}
			out, err := t.run(r.Context(), h, p.Arguments)
			res := map[string]any{"content": []map[string]string{{"type": "text", "text": out}}}
			if err != nil {
				res = map[string]any{"isError": true, "content": []map[string]string{{"type": "text", "text": err.Error()}}}
			}
			writeRPC(w, req.ID, res, nil)
			return
		}
		writeRPC(w, req.ID, nil, &rpcErr{-32602, "unknown tool " + p.Name})
	default:
		writeRPC(w, req.ID, nil, &rpcErr{-32601, "method not found: " + req.Method})
	}
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, result any, e *rpcErr) {
	if id == nil {
		id = json.RawMessage("null")
	}
	msg := map[string]any{"jsonrpc": "2.0", "id": id}
	if e != nil {
		msg["error"] = e
	} else {
		msg["result"] = result
	}
	writeJSON(w, msg)
}
