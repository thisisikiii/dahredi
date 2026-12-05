// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package hub

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"text/template"
	"time"

	"github.com/thisisikiii/dahredi/internal/agent"
	"github.com/thisisikiii/dahredi/internal/netx"
	"github.com/thisisikiii/dahredi/internal/version"
)

// Handler returns the hub's HTTP handler.
func (h *Hub) Handler() http.Handler {
	m := http.NewServeMux()
	ui, _ := fs.Sub(uiFiles, "ui")
	files := http.FileServerFS(ui)
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Revalidate every time so a CDN or browser never serves a UI from an older release.
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"ok": "true", "version": version.Version})
	})
	m.HandleFunc("GET /install.sh", h.installScript)
	m.HandleFunc("GET /dl/dahredi-linux-amd64", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeFile(w, r, h.binPath)
	})

	api := http.NewServeMux()
	api.HandleFunc("GET /api/servers", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, h.listServers(r.Context()))
	})
	api.HandleFunc("POST /api/servers", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Name, Site, Addr string }
		if !decode(w, r, &req) {
			return
		}
		s, cmd, err := h.addServer(req.Name, req.Site, req.Addr)
		if err != nil {
			apiErr(w, err)
			return
		}
		s2 := *s
		s2.Token = ""
		writeJSON(w, map[string]any{"server": s2, "install": cmd})
	})
	api.HandleFunc("GET /api/servers/{name}/install", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		s := h.serverLocked(r.PathValue("name"))
		h.mu.Unlock()
		if s == nil {
			apiErr(w, notFound("no server"))
			return
		}
		writeJSON(w, map[string]string{"install": h.installCmd(s)})
	})
	api.HandleFunc("DELETE /api/servers/{name}", func(w http.ResponseWriter, r *http.Request) {
		if err := h.removeServer(r.PathValue("name")); err != nil {
			apiErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	api.HandleFunc("GET /api/shares", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, h.listShares(r.Context()))
	})
	api.HandleFunc("POST /api/shares", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name, Server, Replica string
			Replicas              []string
		}
		if !decode(w, r, &req) {
			return
		}
		sh, err := h.createShare(r.Context(), req.Name, req.Server, append(req.Replicas, req.Replica))
		if err != nil {
			apiErr(w, err)
			return
		}
		writeJSON(w, sh)
	})
	api.HandleFunc("PATCH /api/shares/{name}", func(w http.ResponseWriter, r *http.Request) {
		// {"replicas":[...]} sets the whole list; {"replica":"x"} adds x;
		// {"replica":""} stops all replication.
		var req struct {
			Replica  string
			Replicas *[]string
		}
		if !decode(w, r, &req) {
			return
		}
		name := r.PathValue("name")
		var err error
		switch {
		case req.Replicas != nil:
			err = h.setReplicas(r.Context(), name, *req.Replicas)
		case req.Replica != "":
			err = h.addReplica(r.Context(), name, req.Replica)
		default:
			err = h.setReplicas(r.Context(), name, nil)
		}
		if err != nil {
			apiErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	api.HandleFunc("POST /api/shares/{name}/sync", func(w http.ResponseWriter, r *http.Request) {
		st, err := h.syncShare(r.Context(), r.PathValue("name"))
		if err != nil && st == nil {
			apiErr(w, err)
			return
		}
		writeJSON(w, st)
	})
	api.HandleFunc("POST /api/shares/{name}/promote", func(w http.ResponseWriter, r *http.Request) {
		sh, err := h.promote(r.Context(), r.PathValue("name"), r.URL.Query().Get("replica"))
		if err != nil {
			apiErr(w, err)
			return
		}
		writeJSON(w, sh)
	})
	api.HandleFunc("DELETE /api/shares/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if r.URL.Query().Get("confirm") != name {
			apiErr(w, bad("deleting a share erases its data on both servers; repeat the name in ?confirm="))
			return
		}
		if err := h.deleteShare(r.Context(), name); err != nil {
			apiErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	api.HandleFunc("GET /api/shares/{name}/ls", func(w http.ResponseWriter, r *http.Request) {
		ents, err := h.ls(r, r.PathValue("name"), r.URL.Query().Get("path"))
		if err != nil {
			apiErr(w, err)
			return
		}
		writeJSON(w, ents)
	})
	api.HandleFunc("GET /api/shares/{name}/file", func(w http.ResponseWriter, r *http.Request) {
		h.proxyFile(w, r, "GET")
	})
	api.HandleFunc("PUT /api/shares/{name}/file", func(w http.ResponseWriter, r *http.Request) {
		h.proxyFile(w, r, "PUT")
	})
	api.HandleFunc("DELETE /api/shares/{name}/file", func(w http.ResponseWriter, r *http.Request) {
		h.proxyFile(w, r, "DELETE")
	})
	api.HandleFunc("POST /api/shares/{name}/fs", func(w http.ResponseWriter, r *http.Request) {
		var op agent.FSOp
		if !decode(w, r, &op) {
			return
		}
		op.Share = r.PathValue("name")
		out, err := h.fsop(r.Context(), op)
		if err != nil {
			apiErr(w, err)
			return
		}
		writeJSON(w, out)
	})
	m.Handle("/api/", h.consoleAuth(api))
	h.ssoRoutes(m)

	m.Handle("POST /mcp", h.auth(http.HandlerFunc(h.mcp)))
	m.HandleFunc("POST /mcp/{token}", func(w http.ResponseWriter, r *http.Request) {
		// Token in the path, for MCP clients that can't send headers.
		if subtle.ConstantTimeCompare([]byte(r.PathValue("token")), h.admin) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.mcp(w, r)
	})
	mcpGet := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		http.Error(w, "this MCP endpoint answers POST only (no SSE stream)", http.StatusMethodNotAllowed)
	}
	m.HandleFunc("GET /mcp", mcpGet)
	m.HandleFunc("GET /mcp/{token}", mcpGet)
	return m
}

func (h *Hub) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !netx.BearerOK(r, h.admin) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="dahredi"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// consoleAuth accepts the admin token, or a console session cookie from SSO
// sign-in together with the console header (which a cross-site form cannot send).
func (h *Hub) consoleAuth(next http.Handler) http.Handler {
	tok := h.auth(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" && r.Header.Get(csrfHeader) == "1" && h.sso.user(r) != "" {
			next.ServeHTTP(w, r)
			return
		}
		tok.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func apiErr(w http.ResponseWriter, err error) {
	code := http.StatusBadGateway
	var es *errStatus
	if errors.As(err, &es) {
		code = es.code
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v); err != nil {
		apiErr(w, bad("bad JSON: %v", err))
		return false
	}
	return true
}

func (h *Hub) ls(r *http.Request, share, path string) ([]agent.Entry, error) {
	p, err := h.primaryOf(share)
	if err != nil {
		return nil, err
	}
	var ents []agent.Entry
	err = h.call(r.Context(), p, "GET", "/v1/ls", url.Values{"share": {share}, "path": {path}}, nil, &ents)
	return ents, err
}

// fsop runs a copy, move or mkdir on the share's primary.
func (h *Hub) fsop(ctx context.Context, op agent.FSOp) (map[string]string, error) {
	p, err := h.primaryOf(op.Share)
	if err != nil {
		return nil, err
	}
	var out map[string]string
	err = h.callTimeout(ctx, p, 10*time.Minute, "POST", "/v1/fsop", nil, op, &out)
	if es := (*errStatus)(nil); errors.As(err, &es) && es.code == http.StatusNotFound && strings.Contains(es.msg, "404 page not found") {
		return nil, &errStatus{http.StatusNotImplemented, fmt.Sprintf("%s runs an older Dahredi node without copy and move; upgrade it with its install command", p.Name)}
	}
	return out, err
}

// proxyFile passes file reads, writes and deletes to the share's primary.
func (h *Hub) proxyFile(w http.ResponseWriter, r *http.Request, method string) {
	share := r.PathValue("name")
	p, err := h.primaryOf(share)
	if err != nil {
		apiErr(w, err)
		return
	}
	q := url.Values{"share": {share}, "path": {r.URL.Query().Get("path")}}
	for _, k := range []string{"append", "mode", "recursive"} {
		if v := r.URL.Query().Get(k); v != "" {
			q.Set(k, v)
		}
	}
	var body io.Reader
	if method == "PUT" {
		body = r.Body
	}
	resp, err := h.raw(r.Context(), p, 10*time.Minute, method, "/v1/raw", q, body)
	if err != nil {
		apiErr(w, err)
		return
	}
	defer resp.Body.Close()
	for _, k := range []string{"Content-Type", "Content-Length"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

var installTmpl = template.Must(template.New("install").Parse(`#!/bin/sh
# Dahredi node installer. Usage: curl -fsSL {{.URL}}/install.sh | sudo sh -s -- <agent-token>
set -eu
TOKEN="${1:-}"
[ -n "$TOKEN" ] || { echo "usage: install.sh <agent-token>" >&2; exit 1; }
[ "$(id -u)" = 0 ] || { echo "run as root" >&2; exit 1; }
ROOT="${DAHREDI_ROOT:-/data/dahredi}"

curl -fsSL -o /usr/local/bin/dahredi.new {{.URL}}/dl/dahredi-linux-amd64
chmod 0755 /usr/local/bin/dahredi.new
mv /usr/local/bin/dahredi.new /usr/local/bin/dahredi

mkdir -p /var/lib/dahredi "$ROOT"
chmod 0700 /var/lib/dahredi
umask 077
printf '%s\n' "$TOKEN" > /var/lib/dahredi/agent.token

cat > /etc/systemd/system/dahredi-node.service <<EOF
[Unit]
Description=Dahredi storage node (NFSv4.1/4.2 + agent API)
Documentation=https://github.com/thisisikiii/dahredi
After=network-online.target tailscaled.service
Wants=network-online.target

[Service]
ExecStart=/usr/local/bin/dahredi node -root $ROOT
Restart=always
RestartSec=2
LimitNOFILE=65536
MemoryMax=256M
CapabilityBoundingSet=CAP_DAC_READ_SEARCH CAP_DAC_OVERRIDE CAP_FOWNER CAP_CHOWN CAP_FSETID CAP_MKNOD CAP_SETUID CAP_SETGID
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=$ROOT /var/lib/dahredi
ProtectHome=read-only
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable dahredi-node >/dev/null 2>&1
systemctl restart dahredi-node
sleep 1
systemctl is-active dahredi-node
/usr/local/bin/dahredi version
`))

func (h *Hub) installScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript")
	if err := installTmpl.Execute(w, map[string]string{"URL": h.publicURL}); err != nil {
		http.Error(w, fmt.Sprint(err), 500)
	}
}
