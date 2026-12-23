package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"agentlite/internal/apps"
)

// Client speaks /v1/* HTTP/JSON over either a live Unix domain socket OR an
// in-process Headless handler using the exact same wire format and envelopes.
type Client struct {
	transport string
	sockPath  string
	httpCli   *http.Client
	closer    func() error
	// baseURL and token are set for a team server reached over TCP.
	baseURL string
	token   string
}

// NewHTTPClientWithToken creates a client for a team server (`agent-lite
// serve`) at baseURL, for example "http://10.0.0.5:19880". Every request
// carries token as a bearer token; pass "" for the routes that need none
// (redeeming an invite). The server answers /v1/* from the token owner's
// tenant, so the same Client methods work as against the desktop app.
func NewHTTPClientWithToken(baseURL, token string) (*Client, error) {
	base, err := NormalizeServerURL(baseURL)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 5 * time.Minute,
		MaxIdleConns:          4,
		IdleConnTimeout:       60 * time.Second,
	}
	return &Client{
		transport: TransportServer,
		httpCli:   &http.Client{Transport: tr},
		baseURL:   base,
		token:     strings.TrimSpace(token),
		closer: func() error {
			tr.CloseIdleConnections()
			return nil
		},
	}, nil
}

// NormalizeServerURL validates a team server URL and returns it as
// scheme://host[:port] with no trailing slash. A bare host[:port] is taken
// as http.
func NormalizeServerURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ErrInvalidArg("server url is required")
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", ErrInvalidArg("invalid server url: " + raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", ErrInvalidArg("server url must be http or https: " + raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

func wrapTeamReachabilityError(baseURL string, err error) error {
	if runtime.GOOS == "darwin" && err != nil && strings.Contains(strings.ToLower(err.Error()), "no route to host") && isPrivateOrLocalURL(baseURL) {
		return fmt.Errorf("team server %s unreachable: %w (macOS 本地网络权限拦截了 Agent Lite.app：请打开「系统设置 → 隐私与安全性 → 本地网络」，将 Agent Lite 开启或先关再开后重试)", baseURL, err)
	}
	return fmt.Errorf("team server %s unreachable: %w", baseURL, err)
}

func isPrivateOrLocalURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if strings.HasSuffix(host, ".local") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// BaseURL returns the team server URL ("" for the local transports).
func (c *Client) BaseURL() string { return c.baseURL }

func (c *Client) endpoint(path string) string {
	if c.baseURL != "" {
		return c.baseURL + path
	}
	return "http://agent-lite.local" + path
}

func (c *Client) authorize(req *http.Request) {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
}

// NewUnixClient creates a live IPC client targeting sockPath.
// Returns ErrUnavailable immediately if the socket is missing or not accepting connections.
func NewUnixClient(sockPath string) (*Client, error) {
	if strings.TrimSpace(sockPath) == "" {
		sockPath = DefaultSocketPath("")
	}
	if _, err := os.Stat(sockPath); err != nil {
		return nil, fmt.Errorf("%w (%s: %v)", ErrUnavailable, sockPath, err)
	}
	probe, err := net.DialTimeout("unix", sockPath, 300*time.Millisecond)
	if err != nil {
		return nil, fmt.Errorf("%w (%s: %v)", ErrUnavailable, sockPath, err)
	}
	_ = probe.Close()

	dialer := &net.Dialer{Timeout: 3 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", sockPath)
		},
	}
	return &Client{
		transport: TransportLive,
		sockPath:  sockPath,
		httpCli:   &http.Client{Transport: tr},
		closer: func() error {
			tr.CloseIdleConnections()
			return nil
		},
	}, nil
}

// NewInProcessClient wraps any Backend (such as *Headless or a test bridge) behind
// the exact same HTTP/JSON & NDJSON client interface without opening any socket.
func NewInProcessClient(backend Backend, transport string, closer func() error) *Client {
	if transport == "" {
		transport = TransportHeadless
	}
	mux := NewMux(backend, transport)
	return &Client{
		transport: transport,
		httpCli:   &http.Client{Transport: &inProcessRoundTripper{handler: mux}},
		closer:    closer,
	}
}

// Transport reports "live" or "headless".
func (c *Client) Transport() string { return c.transport }

// SocketPath returns the connected socket path (empty in headless mode).
func (c *Client) SocketPath() string { return c.sockPath }

// Close releases transport resources (and headless backend if owned).
func (c *Client) Close() error {
	if c == nil || c.closer == nil {
		return nil
	}
	return c.closer()
}

// Do invokes a JSON endpoint and decodes the response Envelope.
func (c *Client) Do(ctx context.Context, method, path string, body any, out any) (Envelope, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return Envelope{}, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint(path), rdr)
	if err != nil {
		return Envelope{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	c.authorize(req)

	resp, err := c.httpCli.Do(req)
	if err != nil {
		if c.transport == TransportLive {
			return Envelope{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		if c.baseURL != "" {
			return Envelope{}, wrapTeamReachabilityError(c.baseURL, err)
		}
		return Envelope{}, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return Envelope{}, err
	}
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return Envelope{}, fmt.Errorf("invalid response from %s %s (HTTP %d): %w", method, path, resp.StatusCode, err)
	}
	if !env.OK {
		if env.Error != nil {
			env.Error.Status = resp.StatusCode
			return env, env.Error
		}
		return env, &APIError{Status: resp.StatusCode, Code: CodeInternal, Message: "request failed"}
	}
	if out != nil && len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return env, fmt.Errorf("decode %s %s response: %w", method, path, err)
		}
	}
	return env, nil
}

// ChatSendStream sends a chat prompt with streaming NDJSON events.
func (c *Client) ChatSendStream(ctx context.Context, reqBody ChatSendRequest, onEvent func(StreamEvent)) (ChatSendResponse, error) {
	reqBody.Stream = true
	b, err := json.Marshal(reqBody)
	if err != nil {
		return ChatSendResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("/v1/chat/send"), bytes.NewReader(b))
	if err != nil {
		return ChatSendResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/x-ndjson")
	c.authorize(req)

	resp, err := c.httpCli.Do(req)
	if err != nil {
		if c.transport == TransportLive {
			return ChatSendResponse{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		return ChatSendResponse{}, err
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "application/json") {
		raw, _ := io.ReadAll(resp.Body)
		var env Envelope
		if json.Unmarshal(raw, &env) == nil && !env.OK && env.Error != nil {
			env.Error.Status = resp.StatusCode
			return ChatSendResponse{}, env.Error
		}
		return ChatSendResponse{}, fmt.Errorf("unexpected HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var final ChatSendResponse
	var streamErr error
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev StreamEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if onEvent != nil {
			onEvent(ev)
		}
		switch ev.Type {
		case "done":
			if ev.Data != nil {
				final = *ev.Data
			}
		case "error":
			streamErr = errors.New(ev.Text)
		}
	}
	if err := sc.Err(); err != nil {
		return final, err
	}
	if streamErr != nil {
		return final, streamErr
	}
	return final, nil
}

// Query helper for building encoded query paths cleanly.
func PathWithQuery(base string, params map[string]string) string {
	if len(params) == 0 {
		return base
	}
	v := url.Values{}
	for k, val := range params {
		if val != "" {
			v.Set(k, val)
		}
	}
	enc := v.Encode()
	if enc == "" {
		return base
	}
	return base + "?" + enc
}

// ---------- In-process HTTP RoundTripper (supports streaming via io.Pipe) ----------

type inProcessRoundTripper struct {
	handler http.Handler
}

func (rt *inProcessRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	pr, pw := io.Pipe()
	headerReady := make(chan struct{})
	rw := &pipeResponseWriter{
		header:      make(http.Header),
		pw:          pw,
		status:      http.StatusOK,
		headerReady: headerReady,
	}

	go func() {
		defer func() {
			rw.signalReady()
			_ = pw.Close()
		}()
		rt.handler.ServeHTTP(rw, req)
	}()

	select {
	case <-headerReady:
	case <-req.Context().Done():
		_ = pr.Close()
		return nil, req.Context().Err()
	}

	return &http.Response{
		StatusCode: rw.status,
		Status:     fmt.Sprintf("%d %s", rw.status, http.StatusText(rw.status)),
		Header:     rw.header.Clone(),
		Body:       pr,
		Request:    req,
	}, nil
}

type pipeResponseWriter struct {
	header      http.Header
	pw          *io.PipeWriter
	status      int
	wroteHeader bool
	headerReady chan struct{}
}

func (w *pipeResponseWriter) Header() http.Header { return w.header }

func (w *pipeResponseWriter) signalReady() {
	if !w.wroteHeader {
		w.wroteHeader = true
		close(w.headerReady)
	}
}

func (w *pipeResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.status = code
	w.signalReady()
}

func (w *pipeResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.pw.Write(p)
}

func (w *pipeResponseWriter) Flush() {
	w.signalReady()
}

// ---------- Synced sessions ----------

// PromoteSession continues a Local Only session as a synced one.
func (c *Client) PromoteSession(ctx context.Context, req PromoteSessionRequest) (SessionSummary, error) {
	var out SessionSummary
	_, err := c.Do(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(req.SessionID)+"/promote", req, &out)
	return out, err
}

// RebindSessionDevice binds a synced session to a device; "" means the
// device that serves this client.
func (c *Client) RebindSessionDevice(ctx context.Context, sessionID, deviceID string) (SessionSummary, error) {
	var out SessionSummary
	_, err := c.Do(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(sessionID)+"/device", RebindSessionRequest{DeviceID: deviceID}, &out)
	return out, err
}

// DeviceExecutorStatus describes the device as an executor of synced threads.
func (c *Client) DeviceExecutorStatus(ctx context.Context) (DeviceExecutorStatusResponse, error) {
	var out DeviceExecutorStatusResponse
	_, err := c.Do(ctx, http.MethodGet, "/v1/device/status", nil, &out)
	return out, err
}

func automationsPath(projectID string) string {
	return "/v1/projects/" + url.PathEscape(projectID) + "/automations"
}

// ListProjectAutomations lists the automations of a Team Project.
func (c *Client) ListProjectAutomations(ctx context.Context, projectID string) (ProjectAutomationsResponse, error) {
	var out ProjectAutomationsResponse
	_, err := c.Do(ctx, http.MethodGet, automationsPath(projectID), nil, &out)
	return out, err
}

// SaveProjectAutomation creates an automation, or changes the one req.ID names.
func (c *Client) SaveProjectAutomation(ctx context.Context, projectID string, req ProjectAutomationRequest) (apps.ScheduledTask, error) {
	method, path := http.MethodPost, automationsPath(projectID)
	if req.ID != "" {
		method, path = http.MethodPatch, path+"/"+url.PathEscape(req.ID)
	}
	var out apps.ScheduledTask
	_, err := c.Do(ctx, method, path, req, &out)
	return out, err
}

// DeleteProjectAutomation deletes an automation.
func (c *Client) DeleteProjectAutomation(ctx context.Context, projectID, id string) (DeleteResponse, error) {
	var out DeleteResponse
	_, err := c.Do(ctx, http.MethodDelete, automationsPath(projectID)+"/"+url.PathEscape(id), nil, &out)
	return out, err
}
