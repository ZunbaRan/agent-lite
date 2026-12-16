package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Use direct loopback connections. Never proxy credentials, follow redirects,
// or reuse a connection across sidecar generations.
var client = &http.Client{
	Transport:     &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (p *process) request(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, p.endpoint+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return client.Do(req)
}

func (p *process) health(ctx context.Context) error {
	resp, err := p.request(ctx, http.MethodGet, "/healthz", nil)
	if err != nil {
		return fmt.Errorf("sidecar health check: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sidecar health check: HTTP %d", resp.StatusCode)
	}
	return nil
}

func (s *Supervisor) InvokeAction(ctx context.Context, spec LaunchSpec, action string, payload map[string]any) (ActionResponse, error) {
	var result ActionResponse
	if action == "" || action == "." || action == ".." {
		return result, errors.New("invalid sidecar action")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return result, err
	}
	m := s.get(spec.ModuleID)
	p, err := m.ensure(ctx, spec, true)
	if err != nil {
		return result, err
	}
	defer m.release(p)
	resp, err := p.request(ctx, http.MethodPost, "/actions/"+url.PathEscape(action), bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return result, fmt.Errorf("sidecar action: HTTP %d", resp.StatusCode)
	}
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return result, err
	}
	if len(raw) > limit {
		return result, errors.New("sidecar response exceeds 1 MiB")
	}
	var decoded *ActionResponse
	if err = json.Unmarshal(raw, &decoded); err != nil {
		return result, fmt.Errorf("invalid sidecar response: %w", err)
	}
	if decoded == nil {
		return result, errors.New("invalid sidecar response: expected an object")
	}
	return *decoded, nil
}

func (p *process) shutdown(timeout time.Duration) error {
	select {
	case <-p.done:
		return nil
	default:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if resp, err := p.request(ctx, http.MethodPost, "/shutdown", nil); err == nil {
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			select {
			case <-p.done:
				return nil
			case <-ctx.Done():
			}
		}
	}
	// A cooperative sidecar can close the HTTP connection and exit before
	// Wait observes it. A failed TERM alone does not imply shutdown failed.
	select {
	case <-p.done:
		return nil
	default:
	}
	termErr := signalGroup(p.child, false)
	select {
	case <-p.done:
		return nil
	case <-time.After(timeout):
		if err := signalGroup(p.child, true); err != nil {
			return errors.Join(termErr, err)
		}
		<-p.done
		return nil
	}
}
