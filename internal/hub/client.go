// Copyright (c) 2026 Dahredi authors
// SPDX-License-Identifier: BSD-3-Clause

package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// call sends a JSON request to a node's agent API and decodes the JSON
// reply into out (if non-nil).
func (h *Hub) call(ctx context.Context, s *Server, method, path string, q url.Values, body, out any) error {
	return h.callTimeout(ctx, s, 30*time.Second, method, path, q, body, out)
}

func (h *Hub) callTimeout(ctx context.Context, s *Server, timeout time.Duration, method, path string, q url.Values, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	resp, err := h.raw(ctx, s, timeout, method, path, q, rd)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// raw sends a request with a raw body and returns the response, which
// has a 2xx status. The caller closes its body.
func (h *Hub) raw(ctx context.Context, s *Server, timeout time.Duration, method, path string, q url.Values, body io.Reader) (*http.Response, error) {
	u := s.apiURL() + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	hc := h.hc
	if timeout != 30*time.Second {
		hc = &http.Client{Timeout: timeout}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s unreachable: %w", s.Name, err)
	}
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, &errStatus{resp.StatusCode, fmt.Sprintf("%s: %s", s.Name, bytes.TrimSpace(b))}
	}
	return resp, nil
}
