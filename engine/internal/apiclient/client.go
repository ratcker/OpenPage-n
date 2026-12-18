// Package apiclient handles authenticated requests from the Engine workers.
package apiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Client struct {
	baseURL string
	token   string
	http    http.Client
}

func New(baseURL, token string, timeout time.Duration) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Hostname() == "" || u.User != nil || strings.ContainsAny(baseURL, "?#") {
		return nil, errors.New("API address must be HTTP or HTTPS without credentials, query or fragment")
	}
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r >= 127 }) {
		return nil, errors.New("API token must contain printable ASCII without spaces")
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"), token: token,
		http: http.Client{
			Timeout:       timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Do returns the response to the caller, which checks its status and closes the body.
func (c *Client) Do(ctx context.Context, method, path string, payload any, headers http.Header) (*http.Response, error) {
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, errors.New("could not encode API request")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("could not construct API request")
	}
	if headers != nil {
		req.Header = headers.Clone()
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err == nil {
		return resp, nil
	}
	// Avoid logging the underlying URL or credentials on a transport error.
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, context.DeadlineExceeded
	}
	return nil, errors.New("API request failed")
}

// ReadJSON accepts a single document, including its trailing whitespace in the limit.
func ReadJSON(body io.Reader, dst any, limit int64, strict bool) error {
	r := &io.LimitedReader{R: body, N: limit + 1}
	dec := json.NewDecoder(r)
	if strict {
		dec.DisallowUnknownFields()
	}
	if dec.Decode(dst) != nil || dec.Decode(new(json.RawMessage)) != io.EOF || r.N == 0 {
		return errors.New("invalid or oversized API response")
	}
	return nil
}
