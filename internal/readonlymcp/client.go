package readonlymcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const MaxResponseBytes = 256 << 10
const MaxInputBytes = 32 << 10
const RequestTimeout = 15 * time.Second

var errConfig = errors.New("configure KUBEORCH_CORE_URL and exactly one of KUBEORCH_API_TOKEN or KUBEORCH_API_TOKEN_FILE")
var errResponse = errors.New("core returned an invalid or oversized read response")

type Client struct {
	base             *url.URL
	http             *http.Client
	token, tokenFile string
}

func ConfigFromEnvironment() (*Client, error) {
	return NewClient(os.Getenv("KUBEORCH_CORE_URL"), os.Getenv("KUBEORCH_API_TOKEN"), os.Getenv("KUBEORCH_API_TOKEN_FILE"))
}
func NewClient(rawURL, token, tokenFile string) (*Client, error) {
	u, err := validatedOrigin(rawURL)
	if err != nil {
		return nil, err
	}
	if (token == "") == (tokenFile == "") {
		return nil, errConfig
	}
	transport := coreTransport(u)
	u.Path = "/v1/api"
	u.RawPath = ""
	c := &Client{base: u, token: token, tokenFile: tokenFile,
		http: &http.Client{Transport: transport, Timeout: RequestTimeout, CheckRedirect: rejectRedirect}}

	if _, err = c.credential(); err != nil {
		return nil, err
	}
	return c, nil
}
func (c *Client) credential() (string, error) {
	token := c.token
	if c.tokenFile != "" {
		file, err := os.Open(c.tokenFile)
		if err != nil {
			return "", errConfig
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return "", errConfig
		}
		raw, err := io.ReadAll(io.LimitReader(file, maxTokenBytes+1))
		if err != nil || len(raw) > maxTokenBytes {
			return "", errConfig
		}
		token = strings.TrimSpace(string(raw))
	}
	if len(token) < 16 || len(token) > maxTokenBytes || strings.ContainsAny(token, " \t\r\n") {
		return "", errConfig
	}
	return token, nil
}

type safeHTTPError struct{ status int }

func (e safeHTTPError) Error() string {
	switch e.status {
	case http.StatusUnauthorized:
		return "Core authentication rejected; check the configured token"
	case http.StatusForbidden:
		return "Core denied this operation under the current role, token or resource grants"
	case http.StatusNotFound:
		return "Core resource not found or unavailable to this identity"
	case http.StatusTooManyRequests:
		return "Core rate limit reached; retry later"
	case http.StatusServiceUnavailable:
		return "Core read capability unavailable; no result was inferred"
	default:
		return "Core read request failed"
	}
}
func (c *Client) get(ctx context.Context, path string, query url.Values) (map[string]any, error) {
	return c.getWithLimit(ctx, path, query, MaxResponseBytes)
}

func (c *Client) getWithLimit(ctx context.Context, path string, query url.Values, responseLimit int) (map[string]any, error) {
	token, err := c.credential()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	target := *c.base
	target.Path += path
	target.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, errors.New("core read request could not be constructed")
	}
	request.Header.Set(keyAuthorization, "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Cache-Control", "no-store")
	response, err := c.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("core read canceled or timed out")
		}
		return nil, errors.New("core read transport unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, safeHTTPError{status: response.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, int64(responseLimit)+1))
	if err != nil || len(raw) > responseLimit || !validJSONStructure(raw, true) {
		return nil, errResponse
	}
	var result map[string]any
	if json.Unmarshal(raw, &result) != nil || result == nil {
		return nil, errResponse
	}
	// A token never leaves this local client even if a misconfigured Core echoes it.
	scrubCredential(result, token)
	return result, nil
}
func scrubCredential(value any, token string) {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if text, ok := item.(string); ok {
				v[key] = strings.ReplaceAll(text, token, "[redacted]")
			} else {
				scrubCredential(item, token)
			}
		}
	case []any:
		for i, item := range v {
			if text, ok := item.(string); ok {
				v[i] = strings.ReplaceAll(text, token, "[redacted]")
			} else {
				scrubCredential(item, token)
			}
		}
	}
}

func validatedOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u == nil {
		return nil, errConfig
	}
	if !allChecks(u.Hostname() != "", u.User == nil, u.RawQuery == "", u.Fragment == "", !strings.ContainsAny(raw, "\r\n"),
		stringsContains([]string{"", "/", "/v1/api", "/v1/api/"}, u.Path)) {
		return nil, errConfig
	}
	ip := net.ParseIP(u.Hostname())
	loopback := ip != nil && ip.IsLoopback() || strings.EqualFold(u.Hostname(), "localhost")
	if u.Scheme != "https" && (u.Scheme != "http" || !loopback) {
		return nil, errConfig
	}
	return u, nil
}
func rejectRedirect(*http.Request, []*http.Request) error {
	return errors.New("core redirects are disabled")
}
func coreTransport(u *url.URL) *http.Transport {
	transport := &http.Transport{Proxy: nil,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		MaxIdleConnsPerHost:   4}
	if u.Scheme == "http" && strings.EqualFold(u.Hostname(), "localhost") {
		transport.DialContext = loopbackDial
	}
	return transport
}
func loopbackDial(ctx context.Context, network, address string) (net.Conn, error) {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errConfig
	}
	return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
}
