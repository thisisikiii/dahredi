// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package hub

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeIdP is an OpenID provider that signs in whoever is in *email.
func fakeIdP(t *testing.T, email *string) *httptest.Server {
	var nonce string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]string{"authorization_endpoint": srv.URL + "/authorize", "token_endpoint": srv.URL + "/token"})
		case "/authorize": // consent is instant: bounce back with a code
			q := r.URL.Query()
			nonce = q.Get("nonce")
			if q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "cid" {
				t.Errorf("bad authorize request %v", q)
			}
			http.Redirect(w, r, q.Get("redirect_uri")+"?code=abc&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
		case "/token":
			r.ParseForm()
			if r.Form.Get("code") != "abc" || r.Form.Get("client_secret") != "sec" || r.Form.Get("code_verifier") == "" {
				http.Error(w, `{"error":"invalid_grant"}`, 400)
				return
			}
			claims, _ := json.Marshal(map[string]any{"iss": srv.URL, "aud": "cid", "exp": time.Now().Add(time.Hour).Unix(),
				"nonce": nonce, "email": *email, "email_verified": true})
			tok := "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
			json.NewEncoder(w).Encode(map[string]string{"id_token": tok})
		}
	}))
	return srv
}

func TestSSO(t *testing.T) {
	email := "Admin@Example.com"
	idp := fakeIdP(t, &email)
	defer idp.Close()

	h, err := New(t.TempDir(), "", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(nil)
	defer hs.Close()
	h.publicURL = hs.URL
	if err := h.SetSSO(SSOConfig{Issuer: idp.URL, ClientID: "cid", ClientSecret: "sec", Allow: []string{"admin@example.com"}}); err != nil {
		t.Fatal(err)
	}
	hs.Config.Handler = h.Handler()

	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	api := func(header bool) int {
		req, _ := http.NewRequest("GET", hs.URL+"/api/servers", nil)
		if header {
			req.Header.Set(csrfHeader, "1")
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	if code := api(true); code != 401 {
		t.Fatalf("before sign-in: %d", code)
	}
	resp, err := c.Get(hs.URL + "/auth/login") // follows authorize and callback
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Request.URL.Path != "/" || resp.Request.URL.RawQuery != "" {
		t.Fatalf("landed on %s", resp.Request.URL)
	}
	if code := api(true); code != 200 {
		t.Fatalf("after sign-in: %d", code)
	}
	if code := api(false); code != 401 {
		t.Fatalf("cookie without console header must fail, got %d", code)
	}
	// MCP stays admin-token only.
	mr, _ := c.Post(hs.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if mr.StatusCode != 401 {
		t.Fatalf("mcp with cookie: %d", mr.StatusCode)
	}
	mr.Body.Close()

	// Removing the email from the allow list revokes the session.
	delete(h.sso.allow, "admin@example.com")
	if code := api(true); code != 401 {
		t.Fatalf("revoked session: %d", code)
	}

	// Someone not on the list never gets a session.
	h.sso.allow["admin@example.com"] = true
	email = "stranger@example.com"
	jar2, _ := cookiejar.New(nil)
	c.Jar = jar2
	resp, err = c.Get(hs.URL + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.Contains(resp.Request.URL.RawQuery, "sso_error") {
		t.Fatalf("stranger landed on %s", resp.Request.URL)
	}
	if code := api(true); code != 401 {
		t.Fatalf("stranger got %d", code)
	}

	// A forged cookie is ignored.
	jar2.SetCookies(mustURL(hs.URL), []*http.Cookie{{Name: sessionCookie, Value: h.sso.sign("admin@example.com", "9999999999") + "x"}})
	if code := api(true); code != 401 {
		t.Fatalf("forged cookie: %d", code)
	}
}

func mustURL(s string) *url.URL { u, _ := url.Parse(s); return u }
