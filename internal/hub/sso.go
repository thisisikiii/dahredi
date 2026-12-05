// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package hub

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thisisikiii/dahredi/internal/netx"
)

// SSO lets people sign in to the web console with an OpenID Connect
// provider (Google by default) instead of pasting the admin token. A
// signed-in browser gets a session cookie that the /api routes accept.
// Fleet, MCP clients and scripts keep using the admin token.

// SSOConfig turns on console sign-in. An empty ClientID leaves it off.
type SSOConfig struct {
	Issuer       string   // e.g. https://accounts.google.com
	ClientID     string   //
	ClientSecret string   //
	Allow        []string // email addresses allowed to sign in
}

const (
	sessionCookie = "dahredi_session"
	flowCookie    = "dahredi_oidc"
	sessionTTL    = 30 * 24 * time.Hour
	flowTTL       = 10 * time.Minute
	// Browsers send this header on every console API call. A cross-site form
	// cannot set it, so a session cookie alone never authorizes a request.
	csrfHeader = "X-Dahredi-Console"
)

type sso struct {
	cfg    SSOConfig
	allow  map[string]bool
	key    []byte // signs cookies; delete session.key to sign everyone out
	secure bool
	hc     *http.Client

	mu        sync.Mutex
	authURL   string
	tokenURL  string
	discovery time.Time
}

func newSSO(cfg SSOConfig, dataDir, publicURL string) (*sso, error) {
	if cfg.ClientID == "" {
		return nil, nil
	}
	if cfg.ClientSecret == "" || len(cfg.Allow) == 0 {
		return nil, errors.New("sso: a client secret and at least one allowed email are required")
	}
	key, err := netx.LoadSecret(filepath.Join(dataDir, "session.key"), 32, true)
	if err != nil {
		return nil, err
	}
	s := &sso{cfg: cfg, allow: map[string]bool{}, key: key, secure: strings.HasPrefix(publicURL, "https://"),
		hc: &http.Client{Timeout: 15 * time.Second}}
	s.cfg.Issuer = strings.TrimRight(cfg.Issuer, "/")
	for _, e := range cfg.Allow {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			s.allow[e] = true
		}
	}
	return s, nil
}

// endpoints reads the provider's discovery document, cached for a day.
func (s *sso) endpoints() (authURL, tokenURL string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.authURL != "" && time.Since(s.discovery) < 24*time.Hour {
		return s.authURL, s.tokenURL, nil
	}
	resp, err := s.hc.Get(s.cfg.Issuer + "/.well-known/openid-configuration")
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	var d struct {
		Auth  string `json:"authorization_endpoint"`
		Token string `json:"token_endpoint"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d) != nil || d.Auth == "" || d.Token == "" {
		return "", "", fmt.Errorf("sso: bad discovery document from %s (HTTP %d)", s.cfg.Issuer, resp.StatusCode)
	}
	s.authURL, s.tokenURL, s.discovery = d.Auth, d.Token, time.Now()
	return d.Auth, d.Token, nil
}

// sign and open implement value.mac cookies with HMAC-SHA256.
func (s *sso) sign(fields ...string) string {
	p := base64.RawURLEncoding.EncodeToString([]byte(strings.Join(fields, "\n")))
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (s *sso) open(v string, n int) ([]string, bool) {
	p, mac, ok := strings.Cut(v, ".")
	if !ok {
		return nil, false
	}
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(p))
	got, err := base64.RawURLEncoding.DecodeString(mac)
	if err != nil || !hmac.Equal(got, m.Sum(nil)) {
		return nil, false
	}
	b, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return nil, false
	}
	f := strings.Split(string(b), "\n")
	if len(f) != n {
		return nil, false
	}
	exp, err := strconv.ParseInt(f[n-1], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return nil, false
	}
	return f, true
}

func (s *sso) cookie(name, value, path string, ttl time.Duration) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Path: path, MaxAge: int(ttl.Seconds()), HttpOnly: true,
		Secure: s.secure, SameSite: http.SameSiteLaxMode}
}

// user returns the signed-in email for a request, or "".
// The email must still be on the allow list, so removing it revokes access.
func (s *sso) user(r *http.Request) string {
	if s == nil {
		return ""
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	f, ok := s.open(c.Value, 2)
	if !ok || !s.allow[f[0]] {
		return ""
	}
	return f[0]
}

func randStr() string {
	b := make([]byte, 24)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (h *Hub) ssoLogin(w http.ResponseWriter, r *http.Request) {
	authURL, _, err := h.sso.endpoints()
	if err != nil {
		log.Printf("dahredi hub: %v", err)
		http.Redirect(w, r, "/?sso_error="+url.QueryEscape("The sign-in provider did not answer. Try again, or use the admin token."), http.StatusFound)
		return
	}
	state, nonce, verifier := randStr(), randStr(), randStr()+randStr()
	exp := strconv.FormatInt(time.Now().Add(flowTTL).Unix(), 10)
	http.SetCookie(w, h.sso.cookie(flowCookie, h.sso.sign(state, nonce, verifier, exp), "/auth/", flowTTL))
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {h.sso.cfg.ClientID},
		"redirect_uri":          {h.publicURL + "/auth/callback"},
		"scope":                 {"openid email"},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"prompt":                {"select_account"},
	}
	http.Redirect(w, r, authURL+"?"+q.Encode(), http.StatusFound)
}

func (h *Hub) ssoCallback(w http.ResponseWriter, r *http.Request) {
	fail := func(msg string, err error) {
		if err != nil {
			log.Printf("dahredi hub: sso: %s: %v", msg, err)
		}
		http.SetCookie(w, h.sso.cookie(flowCookie, "", "/auth/", -time.Second))
		http.Redirect(w, r, "/?sso_error="+url.QueryEscape(msg), http.StatusFound)
	}
	c, err := r.Cookie(flowCookie)
	if err != nil {
		fail("The sign-in took too long or cookies are blocked. Try again.", nil)
		return
	}
	f, ok := h.sso.open(c.Value, 4)
	if !ok || r.URL.Query().Get("state") != f[0] {
		fail("The sign-in request did not match. Try again.", nil)
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		fail("Sign-in was cancelled or refused ("+e+").", nil)
		return
	}
	email, err := h.sso.exchange(r.URL.Query().Get("code"), f[2], f[1], h.publicURL+"/auth/callback")
	if err != nil {
		var ne notAllowed
		if errors.As(err, &ne) {
			log.Printf("dahredi hub: sso: refused %s", string(ne))
			fail(string(ne)+" is not allowed to sign in to this hub.", nil)
			return
		}
		fail("Could not finish the sign-in. Try again, or use the admin token.", err)
		return
	}
	log.Printf("dahredi hub: sso: %s signed in", email)
	exp := strconv.FormatInt(time.Now().Add(sessionTTL).Unix(), 10)
	http.SetCookie(w, h.sso.cookie(flowCookie, "", "/auth/", -time.Second))
	http.SetCookie(w, h.sso.cookie(sessionCookie, h.sso.sign(email, exp), "/", sessionTTL))
	http.Redirect(w, r, "/", http.StatusFound)
}

type notAllowed string

func (e notAllowed) Error() string { return string(e) + " is not on the allow list" }

// exchange trades the code for an ID token and returns the verified email.
// The token comes straight from the provider's token endpoint over TLS, so
// per OpenID Connect Core 3.1.3.7 the TLS check stands in for the signature
// check; the claims are still validated here.
func (s *sso) exchange(code, verifier, nonce, redirect string) (string, error) {
	_, tokenURL, err := s.endpoints()
	if err != nil {
		return "", err
	}
	resp, err := s.hc.PostForm(tokenURL, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirect},
		"client_id":     {s.cfg.ClientID},
		"client_secret": {s.cfg.ClientSecret},
		"code_verifier": {verifier},
	})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var tr struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tr); err != nil || resp.StatusCode != 200 || tr.IDToken == "" {
		return "", fmt.Errorf("token endpoint: HTTP %d %s %v", resp.StatusCode, tr.Error, err)
	}
	parts := strings.Split(tr.IDToken, ".")
	if len(parts) != 3 {
		return "", errors.New("malformed id_token")
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", err
	}
	var cl struct {
		Iss           string          `json:"iss"`
		Aud           json.RawMessage `json:"aud"`
		Exp           int64           `json:"exp"`
		Nonce         string          `json:"nonce"`
		Email         string          `json:"email"`
		EmailVerified any             `json:"email_verified"`
	}
	if err := json.Unmarshal(b, &cl); err != nil {
		return "", err
	}
	if strings.TrimPrefix(cl.Iss, "https://") != strings.TrimPrefix(s.cfg.Issuer, "https://") {
		return "", fmt.Errorf("id_token issuer %q", cl.Iss)
	}
	var aud []string
	if json.Unmarshal(cl.Aud, &aud) != nil {
		aud = []string{strings.Trim(string(cl.Aud), `"`)}
	}
	if !contains(aud, s.cfg.ClientID) {
		return "", errors.New("id_token audience is not this client")
	}
	if time.Now().Unix() > cl.Exp || cl.Nonce != nonce {
		return "", errors.New("id_token expired or nonce mismatch")
	}
	if cl.EmailVerified != true && cl.EmailVerified != "true" {
		return "", errors.New("email not verified by the provider")
	}
	email := strings.ToLower(cl.Email)
	if !s.allow[email] {
		return "", notAllowed(email)
	}
	return email, nil
}

func contains(l []string, v string) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

// ssoRoutes adds /auth/* to the mux. /auth/config is public so the sign-in
// page knows whether to show the SSO button.
func (h *Hub) ssoRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /auth/config", func(w http.ResponseWriter, r *http.Request) {
		cfg := map[string]any{"sso": h.sso != nil}
		if h.sso != nil {
			cfg["provider"] = providerName(h.sso.cfg.Issuer)
		}
		writeJSON(w, cfg)
	})
	m.HandleFunc("GET /auth/me", func(w http.ResponseWriter, r *http.Request) {
		if u := h.sso.user(r); u != "" {
			writeJSON(w, map[string]string{"email": u})
			return
		}
		http.Error(w, "not signed in", http.StatusUnauthorized)
	})
	m.HandleFunc("POST /auth/logout", func(w http.ResponseWriter, r *http.Request) {
		if h.sso != nil {
			http.SetCookie(w, h.sso.cookie(sessionCookie, "", "/", -time.Second))
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if h.sso == nil {
		return
	}
	m.HandleFunc("GET /auth/login", h.ssoLogin)
	m.HandleFunc("GET /auth/callback", h.ssoCallback)
}

func providerName(issuer string) string {
	if strings.Contains(issuer, "accounts.google.com") {
		return "Google"
	}
	u, err := url.Parse(issuer)
	if err != nil {
		return "SSO"
	}
	return u.Host
}

// LoadSSO builds the config from hub flags. The secret is read from a file
// so it can come from a Docker secret.
func LoadSSO(issuer, clientID, secretFile, allow string) (SSOConfig, error) {
	cfg := SSOConfig{Issuer: issuer, ClientID: clientID, Allow: strings.Split(allow, ",")}
	if clientID == "" {
		return cfg, nil
	}
	b, err := os.ReadFile(secretFile)
	if err != nil {
		return cfg, fmt.Errorf("sso client secret: %w", err)
	}
	cfg.ClientSecret = strings.TrimSpace(string(b))
	return cfg, nil
}
