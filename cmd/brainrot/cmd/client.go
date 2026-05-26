package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// client is a thin HTTP wrapper over the brainrot REST API.
// It is not safe for use without first calling rootCmd.PersistentPreRunE
// (which constructs it from flags / env / config).
type client struct {
	server string
	token  string
	hc     *http.Client
}

func newClient(server, token string) *client {
	return &client{
		server: strings.TrimRight(server, "/"),
		token:  token,
		hc:     &http.Client{Timeout: 30 * time.Second},
	}
}

// apiError is the structured error returned to commands when the server
// answers with non-2xx. The CLI's exit code (in cmd.runE wrappers) is keyed
// off Status.
type apiError struct {
	Status int
	Method string
	Path   string
	Body   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s %s: %d %s", e.Method, e.Path, e.Status, strings.TrimSpace(e.Body))
}

// do issues an authenticated request. body may be nil (for GET/DELETE) or any
// json-serializable value (encoded). out is the JSON decoding target for 2xx
// responses; pass nil to discard the body.
//
// Headers always include Authorization unless token is empty (`auth login`
// is the only caller that takes this path).
func (c *client) do(method, path string, body, out any) error {
	if c.server == "" {
		return fmt.Errorf("no server configured (set BRAINROT_SERVER_URL or --server)")
	}

	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode body: %w", err)
		}
		reqBody = bytes.NewReader(b)
	}

	req, err := http.NewRequest(method, c.server+path, reqBody)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		return &apiError{
			Status: resp.StatusCode,
			Method: method,
			Path:   path,
			Body:   string(b),
		}
	}

	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil && err != io.EOF {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// get / post / patch / del are sugar over do for the common verbs.
func (c *client) get(path string, out any) error            { return c.do(http.MethodGet, path, nil, out) }
func (c *client) post(path string, body, out any) error     { return c.do(http.MethodPost, path, body, out) }
func (c *client) patch(path string, body, out any) error    { return c.do(http.MethodPatch, path, body, out) }
func (c *client) del(path string) error                     { return c.do(http.MethodDelete, path, nil, nil) }

// postJSON is a one-shot POST used by the bootstrap flow (auth login),
// which needs to run without the global authenticated client — instead it
// drives a custom *http.Client (cookie-jar enabled) to acquire a session.
// body and out can be nil.
func postJSON(hc *http.Client, url string, body, out any) error {
	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(b)
	}
	req, err := http.NewRequest(http.MethodPost, url, reqBody)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s: %d %s", url, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// withQuery is a small URL builder for list endpoints with optional params.
// Empty values are dropped so the server defaults kick in.
func withQuery(path string, params map[string]string) string {
	if len(params) == 0 {
		return path
	}
	q := url.Values{}
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}
