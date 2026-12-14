package sysmgr

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ==================== GITHUB CONNECTOR TESTS ====================

func TestGitHubClientEndpointsAndReadOnlyGuard(t *testing.T) {
	var createdTitle string
	var createdLabels []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghp_test_token" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Bad credentials"})
			return
		}
		if r.Header.Get("Accept") != "application/vnd.github+json" {
			t.Errorf("missing Accept header: %q", r.Header.Get("Accept"))
		}

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       7,
				"login":    "octocat",
				"name":     "The Octocat",
				"html_url": "https://github.com/octocat",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/users/octocat/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "name": "agent-lite", "full_name": "octocat/agent-lite", "stargazers_count": 42, "language": "Go"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/octocat/agent-lite/issues":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 10, "number": 12, "title": "Fix IMAP literal parsing", "state": "open", "user": map[string]any{"login": "alice"}, "labels": []map[string]any{{"name": "bug"}}},
				{"id": 11, "number": 13, "title": "PR disguised as issue", "state": "open", "pull_request": map[string]any{"url": "https://api.github.com/pulls/13"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/octocat/agent-lite/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 20, "number": 13, "title": "Add Telegram bridge", "state": "open", "user": map[string]any{"login": "bob"}, "head": map[string]any{"ref": "feat/tg"}, "base": map[string]any{"ref": "main"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/octocat/agent-lite/issues/12":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 10, "number": 12, "title": "Fix IMAP literal parsing", "state": "open", "body": "Details here", "user": map[string]any{"login": "alice"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/octocat/agent-lite/issues":
			var body struct {
				Title  string   `json:"title"`
				Body   string   `json:"body"`
				Labels []string `json:"labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			createdTitle = body.Title
			createdLabels = body.Labels
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 99, "number": 14, "title": body.Title, "state": "open", "body": body.Body, "html_url": "https://github.com/octocat/agent-lite/issues/14",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/search/code":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{
						"name":       "telegram.go",
						"path":       "app/internal/imbridge/telegram.go",
						"html_url":   "https://github.com/octocat/agent-lite/blob/main/app/internal/imbridge/telegram.go",
						"repository": map[string]any{"full_name": "octocat/agent-lite"},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()

	// 1. Read-Only client verifies reads & blocks CreateIssue
	roClient := NewGitHubClient(GitHubConnectorConfig{
		Enabled:      true,
		Token:        "ghp_test_token",
		BaseURL:      srv.URL,
		DefaultOwner: "octocat",
		ReadOnly:     true,
	})

	user, err := roClient.TestConnection(ctx)
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if user.Login != "octocat" || user.Name != "The Octocat" {
		t.Fatalf("unexpected user: %+v", user)
	}

	repos, err := roClient.ListRepos(ctx, "", 10)
	if err != nil || len(repos) != 1 || repos[0].FullName != "octocat/agent-lite" {
		t.Fatalf("ListRepos: err=%v repos=%+v", err, repos)
	}

	issues, err := roClient.ListIssues(ctx, "", "agent-lite", "open", 10)
	if err != nil {
		t.Fatalf("ListIssues: %v", err)
	}
	// Pull requests must be filtered out of ListIssues
	if len(issues) != 1 || issues[0].Number != 12 || issues[0].Labels[0] != "bug" {
		t.Fatalf("unexpected issues: %+v", issues)
	}

	prs, err := roClient.ListPullRequests(ctx, "", "agent-lite", "open", 10)
	if err != nil || len(prs) != 1 || prs[0].HeadRef != "feat/tg" || prs[0].BaseRef != "main" {
		t.Fatalf("ListPullRequests: err=%v prs=%+v", err, prs)
	}

	issue, err := roClient.GetIssue(ctx, "", "agent-lite", 12)
	if err != nil || issue.Body != "Details here" {
		t.Fatalf("GetIssue: err=%v issue=%+v", err, issue)
	}

	matches, err := roClient.SearchCode(ctx, "TelegramBridge", 5)
	if err != nil || len(matches) != 1 || matches[0].Path != "app/internal/imbridge/telegram.go" {
		t.Fatalf("SearchCode: err=%v matches=%+v", err, matches)
	}

	if _, err := roClient.CreateIssue(ctx, "", "agent-lite", "Blocked title", "body", nil); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected ReadOnly guard error, got %v", err)
	}

	// 2. Read-Write client can CreateIssue
	rwClient := NewGitHubClient(GitHubConnectorConfig{
		Enabled:      true,
		Token:        "ghp_test_token",
		BaseURL:      srv.URL,
		DefaultOwner: "octocat",
		ReadOnly:     false,
	})
	created, err := rwClient.CreateIssue(ctx, "", "agent-lite", "New feature request", "Details", []string{"enhancement"})
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	if created.Number != 14 || createdTitle != "New feature request" || len(createdLabels) != 1 {
		t.Fatalf("unexpected created issue: %+v (title=%q labels=%v)", created, createdTitle, createdLabels)
	}
}

// ==================== EMAIL PRESETS & PURE-GO TLS IMAP/SMTP TESTS ====================

func TestEmailPresetsAndResolution(t *testing.T) {
	if got := len(EmailPresets()); got != 6 {
		t.Fatalf("expected 6 presets, got %d", got)
	}

	cases := []struct {
		email    string
		wantID   string
		wantIMAP string
		wantSMTP string
		wantPort int
	}{
		{"alice@gmail.com", "gmail", "imap.gmail.com", "smtp.gmail.com", 465},
		{"bob@outlook.com", "outlook", "outlook.office365.com", "smtp.office365.com", 587},
		{"12345@qq.com", "qq", "imap.qq.com", "smtp.qq.com", 465},
		{"user@163.com", "163", "imap.163.com", "smtp.163.com", 465},
		{"dev@feishu.cn", "feishu", "imap.feishu.cn", "smtp.feishu.cn", 465},
	}
	for _, tc := range cases {
		resolved := ResolveEmailConfig(EmailConnectorConfig{Email: tc.email})
		if resolved.Preset != tc.wantID || resolved.IMAPHost != tc.wantIMAP || resolved.SMTPHost != tc.wantSMTP || resolved.SMTPPort != tc.wantPort {
			t.Errorf("ResolveEmailConfig(%q) = %+v, want preset=%s imap=%s smtp=%s:%d",
				tc.email, resolved, tc.wantID, tc.wantIMAP, tc.wantSMTP, tc.wantPort)
		}
	}

	cfg := EmailConnectorConfig{}
	ApplyEmailPreset(&cfg, "qq")
	if cfg.IMAPHost != "imap.qq.com" || cfg.IMAPPort != 993 || cfg.SMTPHost != "smtp.qq.com" || cfg.SMTPPort != 465 {
		t.Fatalf("ApplyEmailPreset(qq) = %+v", cfg)
	}
}

func makeSelfSignedTestTLS(t *testing.T) (*tls.Config, *tls.Config) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
	parsed, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	srvTLS := &tls.Config{Certificates: []tls.Certificate{cert}}
	cliTLS := &tls.Config{RootCAs: pool, ServerName: "127.0.0.1"}
	return srvTLS, cliTLS
}

func startMockTLSIMAPServer(t *testing.T, srvTLS *tls.Config, wantUser, wantPass string) (int, func()) {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", srvTLS)
	if err != nil {
		t.Fatalf("imap tls.Listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	rawMsg1 := "From: Alice <alice@example.com>\r\n" +
		"To: me@example.com\r\n" +
		"Subject: =?UTF-8?Q?Q4_Roadmap_Update?=\r\n" +
		"Date: Sun, 14 Dec 2026 09:00:00 +0800\r\n" +
		"Message-ID: <m1@example.com>\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		"Hello from Q4 roadmap!"

	bodyB64 := base64.StdEncoding.EncodeToString([]byte("请查收今天的周报总结。\n所有测试已通过。"))
	rawMsg2 := "From: Bob <bob@example.com>\r\n" +
		"To: me@example.com\r\n" +
		"Subject: =?UTF-8?B?5ZGo5oql5oC757uT?=\r\n" +
		"Date: Sun, 14 Dec 2026 10:30:00 +0800\r\n" +
		"Message-ID: <m2@example.com>\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=\"bnd42\"\r\n\r\n" +
		"--bnd42\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		bodyB64 + "\r\n" +
		"--bnd42--\r\n"

	hdr1 := "From: Alice <alice@example.com>\r\nTo: me@example.com\r\nSubject: =?UTF-8?Q?Q4_Roadmap_Update?=\r\nDate: Sun, 14 Dec 2026 09:00:00 +0800\r\nMessage-ID: <m1@example.com>\r\n"
	hdr2 := "From: Bob <bob@example.com>\r\nTo: me@example.com\r\nSubject: =?UTF-8?B?5ZGo5oql5oC757uT?=\r\nDate: Sun, 14 Dec 2026 10:30:00 +0800\r\nMessage-ID: <m2@example.com>\r\n"

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				w := bufio.NewWriter(c)
				writeLine := func(s string) {
					_, _ = w.WriteString(s + "\r\n")
					_ = w.Flush()
				}
				writeLine("* OK Mock IMAP4rev1 Ready")
				authed := false
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					parts := strings.SplitN(line, " ", 2)
					if len(parts) < 2 {
						continue
					}
					tag, rest := parts[0], parts[1]
					upper := strings.ToUpper(rest)
					switch {
					case strings.HasPrefix(upper, "LOGIN "):
						if strings.Contains(rest, `"`+wantUser+`"`) && strings.Contains(rest, `"`+wantPass+`"`) {
							authed = true
							writeLine(tag + " OK LOGIN completed")
						} else {
							writeLine(tag + " NO invalid credentials")
						}
					case strings.HasPrefix(upper, "ID "):
						writeLine(`* ID ("name" "mock-imap")`)
						writeLine(tag + " OK ID completed")
					case strings.HasPrefix(upper, "SELECT "):
						if !authed {
							writeLine(tag + " NO not authenticated")
							continue
						}
						writeLine("* 2 EXISTS")
						writeLine(tag + " OK [READ-WRITE] SELECT completed")
					case strings.HasPrefix(upper, "UID SEARCH "):
						if strings.Contains(strings.ToLower(rest), "roadmap") {
							writeLine("* SEARCH 101")
						} else {
							writeLine("* SEARCH 101 102")
						}
						writeLine(tag + " OK SEARCH completed")
					case strings.HasPrefix(upper, "UID FETCH ") && strings.Contains(upper, "HEADER.FIELDS"):
						if strings.Contains(rest, "101") {
							_, _ = fmt.Fprintf(w, "* 1 FETCH (UID 101 BODY[HEADER.FIELDS (SUBJECT FROM TO DATE MESSAGE-ID)] {%d}\r\n%s)\r\n", len(hdr1), hdr1)
						}
						if strings.Contains(rest, "102") {
							_, _ = fmt.Fprintf(w, "* 2 FETCH (UID 102 BODY[HEADER.FIELDS (SUBJECT FROM TO DATE MESSAGE-ID)] {%d}\r\n%s)\r\n", len(hdr2), hdr2)
						}
						_ = w.Flush()
						writeLine(tag + " OK FETCH completed")
					case strings.HasPrefix(upper, "UID FETCH 102"):
						_, _ = fmt.Fprintf(w, "* 2 FETCH (UID 102 BODY[] {%d}\r\n%s)\r\n", len(rawMsg2), rawMsg2)
						_ = w.Flush()
						writeLine(tag + " OK FETCH completed")
					case strings.HasPrefix(upper, "UID FETCH 101"):
						_, _ = fmt.Fprintf(w, "* 1 FETCH (UID 101 BODY[] {%d}\r\n%s)\r\n", len(rawMsg1), rawMsg1)
						_ = w.Flush()
						writeLine(tag + " OK FETCH completed")
					case strings.HasPrefix(upper, "LOGOUT"):
						writeLine("* BYE Logging out")
						writeLine(tag + " OK LOGOUT completed")
						return
					default:
						writeLine(tag + " BAD unknown command")
					}
				}
			}(conn)
		}
	}()

	return port, func() {
		_ = ln.Close()
		wg.Wait()
	}
}

func startMockSTARTTLSSMTPServer(t *testing.T, srvTLS *tls.Config, wantUser, wantPass string) (int, *[]string, *sync.Mutex, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("smtp net.Listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	var mu sync.Mutex
	var received []string

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				w := bufio.NewWriter(c)
				writeLine := func(s string) {
					_, _ = w.WriteString(s + "\r\n")
					_ = w.Flush()
				}
				writeLine("220 mock.smtp.local ESMTP Ready")
				tlsUpgraded := false
				inData := false
				var dataBuf strings.Builder
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimRight(line, "\r\n")
					if inData {
						if trimmed == "." {
							inData = false
							mu.Lock()
							received = append(received, dataBuf.String())
							mu.Unlock()
							dataBuf.Reset()
							writeLine("250 2.0.0 OK queued")
							continue
						}
						dataBuf.WriteString(line)
						continue
					}
					upper := strings.ToUpper(trimmed)
					switch {
					case strings.HasPrefix(upper, "EHLO "):
						writeLine("250-mock.smtp.local")
						if !tlsUpgraded {
							writeLine("250-STARTTLS")
						}
						writeLine("250 AUTH PLAIN")
					case upper == "STARTTLS":
						writeLine("220 Ready to start TLS")
						tc := tls.Server(c, srvTLS)
						if err := tc.Handshake(); err != nil {
							return
						}
						c = tc
						r = bufio.NewReader(c)
						w = bufio.NewWriter(c)
						tlsUpgraded = true
					case strings.HasPrefix(upper, "AUTH PLAIN "):
						b64 := strings.TrimSpace(trimmed[len("AUTH PLAIN "):])
						dec, _ := base64.StdEncoding.DecodeString(b64)
						fields := strings.Split(string(dec), "\x00")
						if len(fields) == 3 && fields[1] == wantUser && fields[2] == wantPass {
							writeLine("235 2.7.0 Authentication successful")
						} else {
							writeLine("535 5.7.8 Authentication failed")
						}
					case strings.HasPrefix(upper, "NOOP"):
						writeLine("250 OK")
					case strings.HasPrefix(upper, "MAIL FROM:"):
						writeLine("250 OK")
					case strings.HasPrefix(upper, "RCPT TO:"):
						writeLine("250 OK")
					case upper == "DATA":
						inData = true
						writeLine("354 End data with <CR><LF>.<CR><LF>")
					case upper == "QUIT":
						writeLine("221 Bye")
						return
					default:
						writeLine("500 Unrecognized command")
					}
				}
			}(conn)
		}
	}()

	return port, &received, &mu, func() {
		_ = ln.Close()
		wg.Wait()
	}
}

func TestEmailClientFullIMAPAndSMTPFlows(t *testing.T) {
	srvTLS, cliTLS := makeSelfSignedTestTLS(t)
	imapPort, stopIMAP := startMockTLSIMAPServer(t, srvTLS, "me@example.com", "app-secret-42")
	defer stopIMAP()
	smtpPort, smtpReceived, smtpMu, stopSMTP := startMockSTARTTLSSMTPServer(t, srvTLS, "me@example.com", "app-secret-42")
	defer stopSMTP()

	baseCfg := EmailConnectorConfig{
		Enabled:     true,
		Preset:      "custom",
		Email:       "me@example.com",
		Password:    "app-secret-42",
		DisplayName: "Agent User",
		IMAPHost:    "127.0.0.1",
		IMAPPort:    imapPort,
		SMTPHost:    "127.0.0.1",
		SMTPPort:    smtpPort,
		ReadOnly:    true,
	}

	roClient := NewEmailClient(baseCfg)
	roClient.SetTLSConfig(cliTLS)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. TestConnection checks both TLS IMAP login + STARTTLS SMTP auth
	res, err := roClient.TestConnection(ctx)
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if !res.IMAPOK || !res.SMTPOK || res.InboxCount != 2 {
		t.Fatalf("unexpected EmailTestResult: %+v", res)
	}

	// 2. ListInbox returns newest first with decoded MIME UTF-8 subjects
	inbox, err := roClient.ListInbox(ctx, 10)
	if err != nil {
		t.Fatalf("ListInbox: %v", err)
	}
	if len(inbox) != 2 {
		t.Fatalf("expected 2 emails, got %d", len(inbox))
	}
	if inbox[0].UID != 102 || inbox[0].Subject != "周报总结" {
		t.Fatalf("unexpected newest email: %+v", inbox[0])
	}
	if inbox[1].UID != 101 || inbox[1].Subject != "Q4 Roadmap Update" {
		t.Fatalf("unexpected older email: %+v", inbox[1])
	}

	// 3. SearchMail returns matching UID
	found, err := roClient.SearchMail(ctx, "Roadmap", 5)
	if err != nil || len(found) != 1 || found[0].UID != 101 {
		t.Fatalf("SearchMail: err=%v found=%+v", err, found)
	}

	// 4. ReadMail decodes multipart base64 UTF-8 body cleanly
	full, err := roClient.ReadMail(ctx, 102)
	if err != nil {
		t.Fatalf("ReadMail: %v", err)
	}
	if full.Subject != "周报总结" || !strings.Contains(full.Body, "请查收今天的周报总结") {
		t.Fatalf("unexpected ReadMail result: %+v", full)
	}

	// 5. SendMail blocked when ReadOnly == true
	if err := roClient.SendMail(ctx, []string{"friend@example.com"}, "Hi", "Blocked body"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected read-only guard on SendMail, got %v", err)
	}

	// 6. SendMail succeeds when ReadOnly == false
	rwCfg := baseCfg
	rwCfg.ReadOnly = false
	rwClient := NewEmailClient(rwCfg)
	rwClient.SetTLSConfig(cliTLS)
	if err := rwClient.SendMail(ctx, []string{"friend@example.com"}, "测试主题", "Hello pure-Go SMTP!"); err != nil {
		t.Fatalf("SendMail: %v", err)
	}

	smtpMu.Lock()
	gotCount := len(*smtpReceived)
	gotBody := ""
	if gotCount > 0 {
		gotBody = (*smtpReceived)[0]
	}
	smtpMu.Unlock()
	if gotCount != 1 || !strings.Contains(gotBody, "To: friend@example.com") {
		t.Fatalf("unexpected SMTP received (%d): %q", gotCount, gotBody)
	}

	// 7. Invalid password fails TestConnection
	badCfg := baseCfg
	badCfg.Password = "wrong-pass-" + strconv.Itoa(imapPort)
	badClient := NewEmailClient(badCfg)
	badClient.SetTLSConfig(cliTLS)
	if _, err := badClient.TestConnection(ctx); err == nil {
		t.Fatalf("expected bad password TestConnection to fail")
	}
}
