// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

// Package hub is Dahredi's control plane. It keeps the registry of nodes
// and shares, creates shares on the node you choose, mirrors shares to a
// replica node on a schedule, and serves the web UI, a JSON API and an
// MCP endpoint. Nodes keep serving NFS when the hub is down.
package hub

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/thisisikiii/dahredi/internal/agent"
	"github.com/thisisikiii/dahredi/internal/netx"
	"github.com/thisisikiii/dahredi/internal/version"
)

//go:embed ui
var uiFiles embed.FS

// Server is a registered node.
type Server struct {
	Name    string    `json:"name"`
	Site    string    `json:"site"`
	Addr    string    `json:"addr"` // tailnet IP
	NFSPort int       `json:"nfsPort"`
	APIPort int       `json:"apiPort"`
	Token   string    `json:"token,omitempty"`
	Added   time.Time `json:"added"`
}

func (s *Server) apiURL() string { return fmt.Sprintf("http://%s:%d", s.Addr, s.APIPort) }

// Share is a directory on its primary node, optionally mirrored to a
// replica node.
type Share struct {
	Name    string    `json:"name"`
	Primary string    `json:"primary"`
	Replica string    `json:"replica,omitempty"`
	Created time.Time `json:"created"`
	Sync    SyncState `json:"sync"`
}

// SyncState is the outcome of the last replica pass.
type SyncState struct {
	At      time.Time         `json:"at,omitzero"`
	OK      bool              `json:"ok"`
	Err     string            `json:"err,omitempty"`
	Result  *agent.SyncResult `json:"result,omitempty"`
	Running bool              `json:"running"`
}

type state struct {
	Servers []*Server `json:"servers"`
	Shares  []*Share  `json:"shares"`
}

// Hub is the control plane.
type Hub struct {
	dataDir   string
	publicURL string
	binPath   string
	every     time.Duration
	admin     []byte
	hc        *http.Client
	sso       *sso // nil when console SSO is off

	mu sync.Mutex
	st state
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// Main runs the hub.
func Main(args []string) {
	fl := flag.NewFlagSet("hub", flag.ExitOnError)
	listen := fl.String("listen", ":8080", "HTTP address")
	data := fl.String("data", "/var/lib/dahredi-hub", "state directory")
	public := fl.String("public-url", "https://dahredi.thiscloud.site", "public URL, used in install commands and MCP links")
	every := fl.Duration("sync-every", 5*time.Minute, "replica sync interval")
	bin := fl.String("bin", "", "binary served at /dl/dahredi-linux-amd64 (default: this executable)")
	issuer := fl.String("oidc-issuer", "https://accounts.google.com", "OpenID Connect issuer for console sign-in")
	clientID := fl.String("oidc-client-id", "", "OAuth client ID; set it to turn on console sign-in with SSO")
	secretFile := fl.String("oidc-client-secret-file", "/run/secrets/dahredi_oidc_secret", "file holding the OAuth client secret")
	allow := fl.String("oidc-allow", "", "comma-separated emails allowed to sign in to the console")
	fl.Parse(args)

	h, err := New(*data, strings.TrimRight(*public, "/"), *bin, *every)
	if err != nil {
		log.Fatal(err)
	}
	cfg, err := LoadSSO(*issuer, *clientID, *secretFile, *allow)
	if err == nil {
		err = h.SetSSO(cfg)
	}
	if err != nil {
		log.Fatal(err)
	}
	if h.sso != nil {
		log.Printf("dahredi hub: console sign-in with %s for %s", providerName(cfg.Issuer), *allow)
	}
	log.Printf("dahredi %s hub on %s, public %s, %d servers, %d shares", version.Version, *listen, h.publicURL, len(h.st.Servers), len(h.st.Shares))
	go h.scheduler(context.Background())
	srv := &http.Server{Addr: *listen, Handler: h.Handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

// New loads or creates the hub state in dataDir.
func New(dataDir, publicURL, binPath string, every time.Duration) (*Hub, error) {
	admin, err := netx.LoadSecret(filepath.Join(dataDir, "admin.token"), 32, true)
	if err != nil {
		return nil, err
	}
	if binPath == "" {
		if binPath, err = os.Executable(); err != nil {
			return nil, err
		}
	}
	h := &Hub{dataDir: dataDir, publicURL: publicURL, binPath: binPath, every: every, admin: admin,
		hc: &http.Client{Timeout: 30 * time.Second}}
	b, err := os.ReadFile(filepath.Join(dataDir, "state.json"))
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &h.st); err != nil {
			return nil, fmt.Errorf("state.json: %w", err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	for _, s := range h.st.Shares {
		s.Sync.Running = false
	}
	return h, nil
}

// SetSSO turns on console sign-in with an OpenID Connect provider.
func (h *Hub) SetSSO(cfg SSOConfig) error {
	s, err := newSSO(cfg, h.dataDir, h.publicURL)
	if err != nil {
		return err
	}
	h.sso = s
	return nil
}

// saveLocked writes the state atomically. Call with h.mu held.
func (h *Hub) saveLocked() error {
	b, err := json.MarshalIndent(h.st, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(h.dataDir, "state.json")
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

func (h *Hub) serverLocked(name string) *Server {
	for _, s := range h.st.Servers {
		if s.Name == name {
			return s
		}
	}
	return nil
}

func (h *Hub) shareLocked(name string) *Share {
	for _, s := range h.st.Shares {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// errStatus carries an HTTP status for API errors.
type errStatus struct {
	code int
	msg  string
}

func (e *errStatus) Error() string { return e.msg }

func bad(format string, a ...any) error {
	return &errStatus{http.StatusBadRequest, fmt.Sprintf(format, a...)}
}

func notFound(format string, a ...any) error {
	return &errStatus{http.StatusNotFound, fmt.Sprintf(format, a...)}
}

// ---- operations shared by the API and MCP ----

// ServerView is a server as shown to users: no token, plus live health.
type ServerView struct {
	Server
	Online bool           `json:"online"`
	Health map[string]any `json:"health,omitempty"`
	Error  string         `json:"error,omitempty"`
}

func (h *Hub) listServers(ctx context.Context) []ServerView {
	h.mu.Lock()
	servers := make([]Server, len(h.st.Servers))
	for i, s := range h.st.Servers {
		servers[i] = *s
	}
	h.mu.Unlock()
	out := make([]ServerView, len(servers))
	var wg sync.WaitGroup
	for i := range servers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := servers[i]
			v := ServerView{Server: s}
			v.Token = ""
			c, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			var health map[string]any
			if err := h.call(c, &s, "GET", "/v1/health", nil, nil, &health); err != nil {
				v.Error = err.Error()
			} else {
				v.Online, v.Health = true, health
			}
			out[i] = v
		}(i)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].Site+out[i].Name < out[j].Site+out[j].Name })
	return out
}

// addServer registers a node and returns the command that installs it.
func (h *Hub) addServer(name, site, addr string) (*Server, string, error) {
	if !nameRE.MatchString(name) {
		return nil, "", bad("server name must match %s", nameRE)
	}
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return nil, "", bad("addr must be an IP address (the node's tailnet IP)")
	}
	site = strings.TrimSpace(site)
	if site == "" {
		site = "default"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.serverLocked(name) != nil {
		return nil, "", &errStatus{http.StatusConflict, "server " + name + " exists"}
	}
	s := &Server{Name: name, Site: site, Addr: ip.String(), NFSPort: 2049, APIPort: 7049, Token: netx.NewToken(), Added: time.Now().UTC()}
	h.st.Servers = append(h.st.Servers, s)
	if err := h.saveLocked(); err != nil {
		return nil, "", err
	}
	return s, h.installCmd(s), nil
}

func (h *Hub) installCmd(s *Server) string {
	return fmt.Sprintf("curl -fsSL %s/install.sh | sudo sh -s -- %s", h.publicURL, s.Token)
}

func (h *Hub) removeServer(name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.serverLocked(name) == nil {
		return notFound("no server %s", name)
	}
	for _, sh := range h.st.Shares {
		if sh.Primary == name || sh.Replica == name {
			return &errStatus{http.StatusConflict, fmt.Sprintf("share %s uses server %s; move or delete it first", sh.Name, name)}
		}
	}
	out := h.st.Servers[:0]
	for _, s := range h.st.Servers {
		if s.Name != name {
			out = append(out, s)
		}
	}
	h.st.Servers = out
	return h.saveLocked()
}

// ShareView is a share with where to mount it.
type ShareView struct {
	Share
	Site        string `json:"site"`
	ReplicaSite string `json:"replicaSite,omitempty"`
	Addr        string `json:"addr"`
	Bytes       int64  `json:"bytes"`
	Files       int    `json:"files"`
	Mount       Mount  `json:"mount"`
}

// Mount holds copy-ready ways to use a share.
type Mount struct {
	Target  string `json:"target"`
	Command string `json:"command"`
	Fstab   string `json:"fstab"`
	Docker  string `json:"docker"`
	Compose string `json:"compose"`
}

func mountFor(s *Server, share string) Mount {
	o := fmt.Sprintf("vers=4.2,port=%d,addr=%s", s.NFSPort, s.Addr)
	return Mount{
		Target:  fmt.Sprintf("%s:/%s", s.Addr, share),
		Command: fmt.Sprintf("sudo mkdir -p /mnt/%[1]s && sudo mount -t nfs4 -o %[2]s %[3]s:/%[1]s /mnt/%[1]s", share, o, s.Addr),
		Fstab:   fmt.Sprintf("%s:/%s  /mnt/%s  nfs4  %s,_netdev,nofail  0  0", s.Addr, share, share, o),
		Docker:  fmt.Sprintf("docker volume create --driver local --opt type=nfs4 --opt o=addr=%s,vers=4.2,port=%d --opt device=:/%s %s", s.Addr, s.NFSPort, share, share),
		Compose: fmt.Sprintf("volumes:\n  %s:\n    driver: local\n    driver_opts:\n      type: nfs4\n      o: \"addr=%s,vers=4.2,port=%d\"\n      device: \":/%s\"", share, s.Addr, s.NFSPort, share),
	}
}

func (h *Hub) listShares(ctx context.Context) []ShareView {
	h.mu.Lock()
	shares := make([]Share, len(h.st.Shares))
	for i, s := range h.st.Shares {
		shares[i] = *s
	}
	servers := map[string]Server{}
	for _, s := range h.st.Servers {
		servers[s.Name] = *s
	}
	h.mu.Unlock()

	// Usage from each primary node, fetched once per node in parallel.
	usage := map[string]map[string]agent.ShareInfo{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, s := range servers {
		wg.Add(1)
		go func(name string, s Server) {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			var infos []agent.ShareInfo
			if h.call(c, &s, "GET", "/v1/shares", nil, nil, &infos) == nil {
				m := map[string]agent.ShareInfo{}
				for _, i := range infos {
					m[i.Name] = i
				}
				mu.Lock()
				usage[name] = m
				mu.Unlock()
			}
		}(name, s)
	}
	wg.Wait()

	out := make([]ShareView, 0, len(shares))
	for _, sh := range shares {
		p := servers[sh.Primary]
		v := ShareView{Share: sh, Site: p.Site, Addr: p.Addr, Mount: mountFor(&p, sh.Name)}
		if r, ok := servers[sh.Replica]; ok {
			v.ReplicaSite = r.Site
		}
		if u, ok := usage[sh.Primary][sh.Name]; ok {
			v.Bytes, v.Files = u.Bytes, u.Files
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// createShare makes the share directory on the primary (and the replica,
// if any) and registers it.
func (h *Hub) createShare(ctx context.Context, name, primary, replica string) (*Share, error) {
	if !nameRE.MatchString(name) {
		return nil, bad("share name must match %s", nameRE)
	}
	h.mu.Lock()
	if h.shareLocked(name) != nil {
		h.mu.Unlock()
		return nil, &errStatus{http.StatusConflict, "share " + name + " exists"}
	}
	p := h.serverLocked(primary)
	var r *Server
	if replica != "" {
		r = h.serverLocked(replica)
	}
	h.mu.Unlock()
	if p == nil {
		return nil, notFound("no server %s", primary)
	}
	if replica != "" && r == nil {
		return nil, notFound("no server %s", replica)
	}
	if r != nil && r.Name == p.Name {
		return nil, bad("the replica must be a different server")
	}
	body := map[string]string{"name": name}
	if err := h.call(ctx, p, "POST", "/v1/shares", nil, body, nil); err != nil {
		return nil, fmt.Errorf("create on %s: %w", p.Name, err)
	}
	if r != nil {
		if err := h.call(ctx, r, "POST", "/v1/shares", nil, body, nil); err != nil {
			return nil, fmt.Errorf("create on replica %s: %w", r.Name, err)
		}
	}
	sh := &Share{Name: name, Primary: p.Name, Created: time.Now().UTC()}
	if r != nil {
		sh.Replica = r.Name
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.shareLocked(name) != nil {
		return nil, &errStatus{http.StatusConflict, "share " + name + " exists"}
	}
	h.st.Shares = append(h.st.Shares, sh)
	return sh, h.saveLocked()
}

// setReplica sets or clears (replica == "") a share's replica.
func (h *Hub) setReplica(ctx context.Context, name, replica string) error {
	h.mu.Lock()
	sh := h.shareLocked(name)
	var r *Server
	if replica != "" {
		r = h.serverLocked(replica)
	}
	h.mu.Unlock()
	if sh == nil {
		return notFound("no share %s", name)
	}
	if replica != "" {
		if r == nil {
			return notFound("no server %s", replica)
		}
		if r.Name == sh.Primary {
			return bad("the replica must be a different server")
		}
		if err := h.call(ctx, r, "POST", "/v1/shares", nil, map[string]string{"name": name}, nil); err != nil {
			return fmt.Errorf("create on replica %s: %w", r.Name, err)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	sh.Replica = replica
	sh.Sync = SyncState{}
	err := h.saveLocked()
	if err == nil && replica != "" {
		go h.syncShare(context.Background(), name)
	}
	return err
}

// deleteShare removes a share and its data on both nodes.
func (h *Hub) deleteShare(ctx context.Context, name string) error {
	h.mu.Lock()
	sh := h.shareLocked(name)
	if sh == nil {
		h.mu.Unlock()
		return notFound("no share %s", name)
	}
	p, r := h.serverLocked(sh.Primary), h.serverLocked(sh.Replica)
	h.mu.Unlock()
	for _, s := range []*Server{p, r} {
		if s != nil {
			if err := h.call(ctx, s, "DELETE", "/v1/shares/"+name, nil, nil, nil); err != nil {
				return fmt.Errorf("delete on %s: %w", s.Name, err)
			}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.st.Shares[:0]
	for _, s := range h.st.Shares {
		if s.Name != name {
			out = append(out, s)
		}
	}
	h.st.Shares = out
	return h.saveLocked()
}

// syncShare runs one replica pass for a share and records the result.
func (h *Hub) syncShare(ctx context.Context, name string) (*SyncState, error) {
	h.mu.Lock()
	sh := h.shareLocked(name)
	if sh == nil {
		h.mu.Unlock()
		return nil, notFound("no share %s", name)
	}
	if sh.Replica == "" {
		h.mu.Unlock()
		return nil, bad("share %s has no replica", name)
	}
	if sh.Sync.Running {
		st := sh.Sync
		h.mu.Unlock()
		return &st, nil
	}
	p, r := h.serverLocked(sh.Primary), h.serverLocked(sh.Replica)
	sh.Sync.Running = true
	h.mu.Unlock()

	var res agent.SyncResult
	err := errors.New("server missing")
	if p != nil && r != nil {
		c, cancel := context.WithTimeout(ctx, 6*time.Hour)
		err = h.callTimeout(c, r, 0, "POST", "/v1/sync", nil,
			agent.SyncRequest{Share: name, Source: p.apiURL(), Token: p.Token}, &res)
		cancel()
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	st := SyncState{At: time.Now().UTC(), OK: err == nil && res.Failed == 0}
	if err != nil {
		st.Err = err.Error()
	} else {
		st.Result = &res
		st.Err = res.Err
	}
	if sh := h.shareLocked(name); sh != nil {
		sh.Sync = st
		h.saveLocked()
	}
	if err != nil {
		log.Printf("dahredi hub: sync %s: %v", name, err)
	}
	return &st, err
}

// promote makes the replica the primary. If the old primary answers, one
// last sync runs first so no completed writes are lost. The old primary
// becomes the replica and is overwritten from the new primary from then on.
func (h *Hub) promote(ctx context.Context, name string) (*Share, error) {
	h.mu.Lock()
	sh := h.shareLocked(name)
	if sh == nil {
		h.mu.Unlock()
		return nil, notFound("no share %s", name)
	}
	if sh.Replica == "" {
		h.mu.Unlock()
		return nil, bad("share %s has no replica", name)
	}
	p := h.serverLocked(sh.Primary)
	h.mu.Unlock()

	c, cancel := context.WithTimeout(ctx, 4*time.Second)
	alive := p != nil && h.call(c, p, "GET", "/v1/health", nil, nil, nil) == nil
	cancel()
	if alive {
		if _, err := h.syncShare(ctx, name); err != nil {
			return nil, fmt.Errorf("final sync before promote failed (primary is up, so not promoting): %w", err)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	sh = h.shareLocked(name)
	sh.Primary, sh.Replica = sh.Replica, sh.Primary
	sh.Sync = SyncState{}
	cp := *sh
	return &cp, h.saveLocked()
}

// scheduler runs replica passes every h.every.
func (h *Hub) scheduler(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var due []string
		h.mu.Lock()
		for _, sh := range h.st.Shares {
			if sh.Replica != "" && !sh.Sync.Running && time.Since(sh.Sync.At) >= h.every {
				due = append(due, sh.Name)
			}
		}
		h.mu.Unlock()
		for _, name := range due {
			go h.syncShare(ctx, name)
		}
	}
}

// primaryOf returns the primary server of a share.
func (h *Hub) primaryOf(name string) (*Server, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	sh := h.shareLocked(name)
	if sh == nil {
		return nil, notFound("no share %s", name)
	}
	p := h.serverLocked(sh.Primary)
	if p == nil {
		return nil, notFound("server %s missing", sh.Primary)
	}
	return p, nil
}
