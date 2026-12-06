package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nvlannasik/nightjar/pkg/telemetry"
)

// HTTPClient is createHttpClient (utils/http/index.ts): a base URL, basic auth when a username is
// set, a per-request timeout, and non-2xx answers as *HTTPError.
type HTTPClient struct {
	hc      *http.Client
	base    string
	user    string
	pass    string
	timeout time.Duration
}

// NewHTTPClient builds a client for one upstream; a nil hc uses http.DefaultClient.
func NewHTTPClient(hc *http.Client, u Upstream, timeout time.Duration) *HTTPClient {
	if hc == nil {
		hc = http.DefaultClient
	}
	traced := *hc // a copy: the caller's client is not changed
	traced.Transport = telemetry.Transport(hc.Transport)
	hc = &traced
	return &HTTPClient{hc: hc, base: u.URL, user: u.Username, pass: u.Password, timeout: timeout}
}

// Get returns the JSON body of a 2xx answer, normalized (see Normalize).
func (c *HTTPClient) Get(ctx context.Context, path string, params url.Values) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	target := strings.TrimRight(c.base, "/") + "/" + strings.TrimLeft(path, "/")
	if len(params) > 0 {
		target += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if c.user != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return nil, c.transportError(ctx, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, c.transportError(ctx, err)
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, &HTTPError{Status: res.StatusCode, Data: errorBody(body),
			Msg: fmt.Sprintf("Request failed with status code %d", res.StatusCode)}
	}
	return Normalize(body)
}

func (c *HTTPClient) transportError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("timeout of %dms exceeded", c.timeout.Milliseconds())
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// errorBody is axios' response.data: parsed JSON when it parses, else the text; nil when empty.
func errorBody(body []byte) any {
	if len(body) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(body, &v) == nil {
		return v
	}
	return string(body)
}
