// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

// Package hub is Dahredi's control plane. It keeps the registry of nodes
// and shares, creates shares on the node you choose, mirrors shares to one
// or more replica nodes on a schedule, and serves the web UI, a JSON API and an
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
	"maps"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// Share is a directory on its primary node, optionally mirrored to one or
// more replica nodes.
type Share struct {
	Name     string    `json:"name"`
	Primary  string    `json:"primary"`
	Replicas []string  `json:"replicas,omitempty"`
	Created  time.Time `json:"created"`
	// Sync sums up the last pass over all replicas; Syncs has each replica's.
	Sync  SyncState            `json:"sync"`
	Syncs map[string]SyncState `json:"syncs,omitempty"`
	// Replica is the single replica of state files from v0.1.x; New moves it into Replicas.
	Replica string `json:"replica,omitempty"`
}

func (sh *Share) hasReplica(name string) bool { return slices.Contains(sh.Replicas, name) }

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
	every     time.Duration // scheduled sync interval
	poll      time.Duration // how often the hub asks primaries for new writes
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
	go h.watch(context.Background())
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
	h := &Hub{dataDir: dataDir, publicURL: publicURL, binPath: binPath, every: every, poll: 5 * time.Second, admin: admin,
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
		if s.Replica != "" { // state from v0.1.x
			if !s.hasReplica(s.Replica) {
				s.Replicas = append(s.Replicas, s.Replica)
				s.Syncs = map[string]SyncState{s.Replica: s.Sync}
			}
			s.Replica = ""
		}
		for r, st := range s.Syncs {
			st.Running = false
			s.Syncs[r] = st
		}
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

func conflict(format string, a ...any) error {
	return &errStatus{http.StatusConflict, fmt.Sprintf(format, a...)}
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
		if sh.Primary == name || sh.hasReplica(name) {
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
	Site         string   `json:"site"`
	ReplicaSites []string `json:"replicaSites,omitempty"` // site of each entry in Replicas
	// Replica and ReplicaSite name the first replica, for clients written
	// before shares could have more than one (Fleet's Dahredi page).
	Replica     string `json:"replica,omitempty"`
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

// copyShare returns a deep copy, safe to use without h.mu.
func copyShare(s *Share) Share {
	c := *s
	c.Replicas = slices.Clone(s.Replicas)
	c.Syncs = maps.Clone(s.Syncs)
	return c
}

func (h *Hub) listShares(ctx context.Context) []ShareView {
	h.mu.Lock()
	shares := make([]Share, len(h.st.Shares))
	for i, s := range h.st.Shares {
		shares[i] = copyShare(s)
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
		for _, r := range sh.Replicas {
			v.ReplicaSites = append(v.ReplicaSites, servers[r].Site)
		}
		if len(sh.Replicas) > 0 {
			v.Replica, v.ReplicaSite = sh.Replicas[0], v.ReplicaSites[0]
		}
		if u, ok := usage[sh.Primary][sh.Name]; ok {
			v.Bytes, v.Files = u.Bytes, u.Files
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// replicaServers checks a replica list for a share whose primary is
// primary, and returns the servers in order. Duplicates are dropped.
func (h *Hub) replicaServers(primary string, names []string) ([]*Server, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []*Server
	seen := map[string]bool{}
	for _, n := range names {
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		if n == primary {
			return nil, bad("a replica must be a different server than the primary (%s)", primary)
		}
		s := h.serverLocked(n)
		if s == nil {
			return nil, notFound("no server %s", n)
		}
		out = append(out, s)
	}
	return out, nil
}

// createShare makes the share directory on the primary and on every
// replica, and registers it.
func (h *Hub) createShare(ctx context.Context, name, primary string, replicas []string) (*Share, error) {
	if !nameRE.MatchString(name) {
		return nil, bad("share name must match %s", nameRE)
	}
	h.mu.Lock()
	exists := h.shareLocked(name) != nil
	p := h.serverLocked(primary)
	h.mu.Unlock()
	if exists {
		return nil, &errStatus{http.StatusConflict, "share " + name + " exists"}
	}
	if p == nil {
		return nil, notFound("no server %s", primary)
	}
	rs, err := h.replicaServers(p.Name, replicas)
	if err != nil {
		return nil, err
	}
	body := map[string]string{"name": name}
	if err := h.call(ctx, p, "POST", "/v1/shares", nil, body, nil); err != nil {
		return nil, fmt.Errorf("create on %s: %w", p.Name, err)
	}
	sh := &Share{Name: name, Primary: p.Name, Created: time.Now().UTC()}
	for _, r := range rs {
		if err := h.call(ctx, r, "POST", "/v1/shares", nil, body, nil); err != nil {
			return nil, fmt.Errorf("create on replica %s: %w", r.Name, err)
		}
		sh.Replicas = append(sh.Replicas, r.Name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.shareLocked(name) != nil {
		return nil, &errStatus{http.StatusConflict, "share " + name + " exists"}
	}
	h.st.Shares = append(h.st.Shares, sh)
	return sh, h.saveLocked()
}

// setReplicas replaces a share's replica list. New replicas get the share
// directory and a first sync. A dropped replica keeps its copy on disk; the
// hub just stops updating it.
func (h *Hub) setReplicas(ctx context.Context, name string, replicas []string) error {
	h.mu.Lock()
	sh := h.shareLocked(name)
	var primary string
	var before []string
	if sh != nil {
		primary, before = sh.Primary, slices.Clone(sh.Replicas)
	}
	h.mu.Unlock()
	if sh == nil {
		return notFound("no share %s", name)
	}
	rs, err := h.replicaServers(primary, replicas)
	if err != nil {
		return err
	}
	var names, added []string
	for _, r := range rs {
		names = append(names, r.Name)
		if !slices.Contains(before, r.Name) {
			if err := h.call(ctx, r, "POST", "/v1/shares", nil, map[string]string{"name": name}, nil); err != nil {
				return fmt.Errorf("create on replica %s: %w", r.Name, err)
			}
			added = append(added, r.Name)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if sh = h.shareLocked(name); sh == nil {
		return notFound("no share %s", name)
	}
	sh.Replicas = names
	for r := range sh.Syncs {
		if !slices.Contains(names, r) {
			delete(sh.Syncs, r)
		}
	}
	if len(names) == 0 {
		sh.Sync, sh.Syncs = SyncState{}, nil
	}
	err = h.saveLocked()
	if err == nil && len(added) > 0 {
		go h.syncTo(context.Background(), name, added, time.Hour)
	}
	return err
}

// addReplica adds one replica (no-op if it is already one).
func (h *Hub) addReplica(ctx context.Context, name, replica string) error {
	h.mu.Lock()
	sh := h.shareLocked(name)
	var cur []string
	if sh != nil {
		cur = slices.Clone(sh.Replicas)
	}
	h.mu.Unlock()
	if sh == nil {
		return notFound("no share %s", name)
	}
	if slices.Contains(cur, replica) {
		return nil
	}
	return h.setReplicas(ctx, name, append(cur, replica))
}

// removeReplica stops replicating a share to one server.
func (h *Hub) removeReplica(ctx context.Context, name, replica string) error {
	h.mu.Lock()
	sh := h.shareLocked(name)
	var cur []string
	if sh != nil {
		cur = slices.Clone(sh.Replicas)
	}
	h.mu.Unlock()
	if sh == nil {
		return notFound("no share %s", name)
	}
	if !slices.Contains(cur, replica) {
		return notFound("%s is not a replica of %s", replica, name)
	}
	return h.setReplicas(ctx, name, slices.DeleteFunc(cur, func(r string) bool { return r == replica }))
}

// deleteShare removes a share and its data on the primary and every replica.
func (h *Hub) deleteShare(ctx context.Context, name string) error {
	h.mu.Lock()
	sh := h.shareLocked(name)
	if sh == nil {
		h.mu.Unlock()
		return notFound("no share %s", name)
	}
	nodes := []*Server{h.serverLocked(sh.Primary)}
	for _, r := range sh.Replicas {
		nodes = append(nodes, h.serverLocked(r))
	}
	h.mu.Unlock()
	for _, s := range nodes {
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

// syncShare runs one pass to every replica of a share and records the result.
func (h *Hub) syncShare(ctx context.Context, name string) (*SyncState, error) {
	return h.syncTo(ctx, name, nil, 0)
}

// syncTo copies a share from its primary to the named replicas (all
// replicas when only is nil), in parallel. Each replica pulls the changes
// itself. The share's Sync sums up the pass; Syncs keeps each replica's.
//
// If a pass is already running, syncTo waits up to wait for it to end and
// then runs its own, so writes made during that pass are copied too. With
// wait 0 it returns the running pass's state at once; if the pass outlasts
// wait, it fails with a conflict.
func (h *Hub) syncTo(ctx context.Context, name string, only []string, wait time.Duration) (*SyncState, error) {
	deadline := time.Now().Add(wait)
	var sh *Share
	for {
		h.mu.Lock()
		sh = h.shareLocked(name)
		if sh == nil {
			h.mu.Unlock()
			return nil, notFound("no share %s", name)
		}
		if len(sh.Replicas) == 0 {
			h.mu.Unlock()
			return nil, bad("share %s has no replica", name)
		}
		if !sh.Sync.Running {
			break // holding h.mu
		}
		st := sh.Sync
		h.mu.Unlock()
		if wait == 0 {
			return &st, nil
		}
		if time.Now().After(deadline) {
			return nil, conflict("a sync of %s is still running; try again when it ends", name)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	targets := sh.Replicas
	if only != nil {
		targets = slices.DeleteFunc(slices.Clone(sh.Replicas), func(r string) bool { return !slices.Contains(only, r) })
	}
	p := h.serverLocked(sh.Primary)
	rs := make([]*Server, len(targets))
	for i, r := range targets {
		rs[i] = h.serverLocked(r)
	}
	sh.Sync.Running = true
	h.mu.Unlock()

	results := make([]SyncState, len(rs))
	var wg sync.WaitGroup
	for i, r := range rs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var res agent.SyncResult
			err := errors.New("server missing")
			if p != nil && r != nil {
				c, cancel := context.WithTimeout(ctx, 6*time.Hour)
				err = h.callTimeout(c, r, 0, "POST", "/v1/sync", nil,
					agent.SyncRequest{Share: name, Source: p.apiURL(), Token: p.Token}, &res)
				cancel()
			}
			st := SyncState{At: time.Now().UTC(), OK: err == nil && res.Failed == 0}
			if err != nil {
				st.Err = err.Error()
				log.Printf("dahredi hub: sync %s to %s: %v", name, targets[i], err)
			} else {
				st.Result, st.Err = &res, res.Err
			}
			results[i] = st
		}()
	}
	wg.Wait()

	// Sum up: OK only if every replica is OK; errors name their replica.
	sum := SyncState{At: time.Now().UTC(), OK: true, Result: &agent.SyncResult{}}
	var errs []string
	for i, st := range results {
		sum.OK = sum.OK && st.OK
		if st.Err != "" {
			errs = append(errs, targets[i]+": "+st.Err)
		}
		if st.Result != nil {
			sum.Result.Copied += st.Result.Copied
			sum.Result.Bytes += st.Result.Bytes
			sum.Result.Deleted += st.Result.Deleted
			sum.Result.Kept += st.Result.Kept
			sum.Result.Failed += st.Result.Failed
			sum.Result.Millis = max(sum.Result.Millis, st.Result.Millis)
		}
	}
	sum.Err = strings.Join(errs, "; ")

	h.mu.Lock()
	defer h.mu.Unlock()
	if sh := h.shareLocked(name); sh != nil {
		if sh.Syncs == nil {
			sh.Syncs = map[string]SyncState{}
		}
		for i, r := range targets {
			if sh.hasReplica(r) {
				sh.Syncs[r] = results[i]
			}
		}
		if only == nil {
			sh.Sync = sum
		} else { // a partial pass keeps the overall verdict honest
			all := sh.Sync
			all.Running = false
			all.OK = true
			var errs []string
			for _, r := range sh.Replicas {
				st, ok := sh.Syncs[r]
				all.OK = all.OK && ok && st.OK
				if st.Err != "" {
					errs = append(errs, r+": "+st.Err)
				}
			}
			all.Err = strings.Join(errs, "; ")
			if all.At.IsZero() {
				all.At = sum.At
			}
			sh.Sync = all
		}
		h.saveLocked()
	}
	if !slices.ContainsFunc(results, func(st SyncState) bool { return st.Result != nil }) {
		return &sum, errors.New(sum.Err) // no replica was reached
	}
	return &sum, nil
}

// promote makes a replica the primary (the first replica when to is
// empty). If the old primary answers, one last sync to that replica runs
// first so no completed writes are lost. The old primary becomes a replica
// and is overwritten from the new primary from then on.
func (h *Hub) promote(ctx context.Context, name, to string) (*Share, error) {
	h.mu.Lock()
	sh := h.shareLocked(name)
	if sh == nil {
		h.mu.Unlock()
		return nil, notFound("no share %s", name)
	}
	if len(sh.Replicas) == 0 {
		h.mu.Unlock()
		return nil, bad("share %s has no replica", name)
	}
	if to == "" {
		to = sh.Replicas[0]
	}
	if !sh.hasReplica(to) {
		h.mu.Unlock()
		return nil, bad("%s is not a replica of %s", to, name)
	}
	p := h.serverLocked(sh.Primary)
	h.mu.Unlock()

	c, cancel := context.WithTimeout(ctx, 4*time.Second)
	alive := p != nil && h.call(c, p, "GET", "/v1/health", nil, nil, nil) == nil
	cancel()
	if alive {
		// Wait for a running pass: its result predates the latest writes.
		st, err := h.syncTo(ctx, name, []string{to}, time.Minute)
		if err == nil && st != nil && !st.OK {
			err = errors.New(st.Err)
		}
		if err != nil {
			return nil, fmt.Errorf("final sync before promote failed (primary is up, so not promoting): %w", err)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	sh = h.shareLocked(name)
	old := sh.Primary
	sh.Primary = to
	sh.Replicas = append(slices.DeleteFunc(sh.Replicas, func(r string) bool { return r == to }), old)
	sh.Sync, sh.Syncs = SyncState{}, nil
	cp := copyShare(sh)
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
			if len(sh.Replicas) > 0 && !sh.Sync.Running && time.Since(sh.Sync.At) >= h.every {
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
