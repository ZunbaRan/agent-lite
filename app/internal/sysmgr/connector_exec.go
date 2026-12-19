package sysmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// ConnectorProbeResult reports non-intrusive local readiness for a Connector
// without forcing network popups or interactive logins.
type ConnectorProbeResult struct {
	ConnectorID  string `json:"connector_id"`
	Ready        bool   `json:"ready"`
	IntranetMode string `json:"intranet_mode,omitempty"`
	Detail       string `json:"detail"`
	DetectedPath string `json:"detected_path,omitempty"`
}

// UpdateConfig saves or clears configuration fields on a Connector without
// changing its connection status or wiping existing action policies.
func (c *ConnectorStore) UpdateConfig(id string, kv map[string]string) (Connector, error) {
	id = NormalizeSkillID(id)
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.mergedLocked()
	conn, ok := m[id]
	if !ok {
		return Connector{}, fmt.Errorf("connector %q not found", id)
	}
	if conn.Config == nil {
		conn.Config = map[string]string{}
	}
	for k, v := range kv {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" {
			delete(conn.Config, k)
		} else {
			conn.Config[k] = v
		}
	}
	c.items[id] = conn
	if err := c.saveLocked(); err != nil {
		return Connector{}, err
	}
	return conn, nil
}

// DiscoverObsidianVaults inspects macOS/Linux Obsidian config to locate existing local Vault directories.
func DiscoverObsidianVaults() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	var candidates []string
	if runtime.GOOS == "darwin" {
		candidates = append(candidates, filepath.Join(home, "Library", "Application Support", "obsidian", "obsidian.json"))
	} else {
		candidates = append(candidates, filepath.Join(home, ".config", "obsidian", "obsidian.json"))
	}
	var vaults []string
	for _, cfgPath := range candidates {
		b, err := os.ReadFile(cfgPath)
		if err != nil {
			continue
		}
		var parsed struct {
			Vaults map[string]struct {
				Path string `json:"path"`
				Open bool   `json:"open"`
			} `json:"vaults"`
		}
		if json.Unmarshal(b, &parsed) != nil {
			continue
		}
		for _, v := range parsed.Vaults {
			p := strings.TrimSpace(v.Path)
			if p == "" {
				continue
			}
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				if v.Open {
					vaults = append([]string{p}, vaults...)
				} else {
					vaults = append(vaults, p)
				}
			}
		}
	}
	return vaults
}

// ProbeEnvironment inspects local CLI binaries, local vaults, or configured
// tokens/webhooks to tell the user whether a Connector is ready on this machine.
func (c *ConnectorStore) ProbeEnvironment(id string) (ConnectorProbeResult, error) {
	conn, ok := c.Get(id)
	if !ok {
		return ConnectorProbeResult{}, fmt.Errorf("connector %q not found", id)
	}
	res := ConnectorProbeResult{
		ConnectorID:  conn.ID,
		IntranetMode: conn.IntranetMode,
	}
	cfg := conn.Config
	switch conn.ID {
	case "apple-pim":
		if runtime.GOOS == "darwin" {
			if p, err := exec.LookPath("osascript"); err == nil {
				res.Ready = true
				res.DetectedPath = p
				res.Detail = "macOS 本机日历 / 提醒事项 / 备忘录环境就绪（100% 离线内网直连）"
				return res, nil
			}
		}
		res.Detail = "仅在 macOS 本机环境可用"
		return res, nil

	case "obsidian":
		vp := strings.TrimSpace(cfg["vault_path"])
		if vp != "" {
			if st, err := os.Stat(vp); err == nil && st.IsDir() {
				res.Ready = true
				res.DetectedPath = vp
				res.Detail = "已绑定 Obsidian Vault：" + vp
				return res, nil
			}
			res.Detail = "配置的 Vault 目录不存在：" + vp
			return res, nil
		}
		vaults := DiscoverObsidianVaults()
		if len(vaults) > 0 {
			res.Ready = true
			res.DetectedPath = vaults[0]
			res.Detail = fmt.Sprintf("自动探测到 %d 个本机 Obsidian Vault（首选：%s）", len(vaults), vaults[0])
			return res, nil
		}
		res.Detail = "未探测到默认 Obsidian Vault，请在连接参数中填入本地 Markdown 目录"
		return res, nil

	case "local-data":
		rp := strings.TrimSpace(cfg["root_path"])
		dp := strings.TrimSpace(cfg["db_path"])
		if rp != "" {
			if st, err := os.Stat(rp); err == nil && st.IsDir() {
				res.Ready = true
				res.DetectedPath = rp
				res.Detail = "受控目录就绪：" + rp
				return res, nil
			}
		}
		if dp != "" {
			if st, err := os.Stat(dp); err == nil && !st.IsDir() {
				res.Ready = true
				res.DetectedPath = dp
				res.Detail = "只读 SQLite 数据库就绪：" + dp
				return res, nil
			}
		}
		res.Detail = "请填写本地受控目录（root_path）或 SQLite 文件路径（db_path）"
		return res, nil

	case "feishu":
		if p, err := exec.LookPath("lark-cli"); err == nil {
			res.Ready = true
			res.DetectedPath = p
			res.Detail = "已检测到本机 lark-cli（" + p + "），可直接受控调用"
			return res, nil
		}
		res.Detail = "未检测到本机 lark-cli 可执行文件，安装并执行 `lark-cli auth login` 后即可就绪"
		return res, nil

	case "wechat":
		wh := strings.TrimSpace(cfg["webhook_url"])
		cliBin := strings.TrimSpace(cfg["cli_bin"])
		if cliBin == "" {
			cliBin = "openclaw-weixin"
		}
		p, cliErr := exec.LookPath(cliBin)
		if wh != "" || cliErr == nil {
			res.Ready = true
			var parts []string
			if wh != "" {
				parts = append(parts, "企微 Webhook 已配置")
			}
			if cliErr == nil {
				res.DetectedPath = p
				parts = append(parts, "个人微信长轮询 CLI 已就绪 ("+p+")")
			}
			res.Detail = strings.Join(parts, " · ")
			return res, nil
		}
		res.Detail = "可填入企业微信群机器人 Webhook URL（内网直通），或安装 openclaw-weixin 扫码长轮询客户端"
		return res, nil

	case "github":
		if strings.TrimSpace(cfg["token"]) != "" {
			res.Ready = true
			res.Detail = "已配置 GitHub Token"
			return res, nil
		}
		if p, err := exec.LookPath("gh"); err == nil {
			res.Ready = true
			res.DetectedPath = p
			res.Detail = "已检测到本机 gh CLI（" + p + "）"
			return res, nil
		}
		res.Detail = "可配置 Personal Access Token（支持内网 GitHub Enterprise BaseURL）或安装本机 gh CLI"
		return res, nil

	case "gitlab":
		if strings.TrimSpace(cfg["base_url"]) != "" && strings.TrimSpace(cfg["token"]) != "" {
			res.Ready = true
			res.Detail = "内网/云端 GitLab API 参数已就绪（" + cfg["base_url"] + "）"
			return res, nil
		}
		if p, err := exec.LookPath("glab"); err == nil {
			res.Ready = true
			res.DetectedPath = p
			res.Detail = "已检测到本机 glab CLI（" + p + "）"
			return res, nil
		}
		res.Detail = "请填写内网或云端 GitLab 地址（base_url）与 Private Token（glpat-...）"
		return res, nil

	case "jira":
		if strings.TrimSpace(cfg["base_url"]) != "" && strings.TrimSpace(cfg["token"]) != "" {
			res.Ready = true
			res.Detail = "Jira 地址与 Token 已配置（" + cfg["base_url"] + "）"
			return res, nil
		}
		res.Detail = "请填写内网/云端 Jira 地址（base_url）与 Personal Access Token"
		return res, nil

	case "email":
		if strings.TrimSpace(cfg["email"]) != "" && strings.TrimSpace(cfg["password"]) != "" {
			res.Ready = true
			res.Detail = "IMAP/SMTP 邮箱凭证已配置（" + cfg["email"] + "）"
			return res, nil
		}
		res.Detail = "请在连接器参数或邮箱设置中填写 IMAP/SMTP 地址、账号与专用密码（支持纯内网邮件服务器）"
		return res, nil

	case "notion", "linear":
		if strings.TrimSpace(cfg["token"]) != "" {
			res.Ready = true
			res.Detail = conn.Name + " API Token 已配置（纯出站 HTTPS，无需公网 IP）"
			return res, nil
		}
		res.Detail = "请在参数栏粘贴 " + conn.Name + " Token（纯出站调用，无需公网回调）"
		return res, nil

	case "slack":
		if strings.TrimSpace(cfg["token"]) != "" || strings.TrimSpace(cfg["webhook_url"]) != "" {
			res.Ready = true
			res.Detail = "Slack 凭证已配置"
			return res, nil
		}
		res.Detail = "请配置 Slack Bot Token（xoxb-...）或 Incoming Webhook URL"
		return res, nil

	case "google-workspace":
		if strings.TrimSpace(cfg["token"]) != "" {
			res.Ready = true
			res.Detail = "Google Workspace Token 已配置（需网络可出站访问 googleapis.com）"
			return res, nil
		}
		if p, err := exec.LookPath("gws-connector"); err == nil {
			res.Ready = true
			res.DetectedPath = p
			res.Detail = "检测到本机 gws-connector（127.0.0.1 回环授权，无需公网 IP）"
			return res, nil
		}
		res.Detail = "无需公网 IP（桌面回环授权），但需可出站访问 Google API；纯隔离内网建议使用飞书、本机日历/备忘录或 Obsidian"
		return res, nil
	}

	if conn.Source == "custom" {
		if len(conn.AllowedHosts) > 0 && (strings.TrimSpace(cfg["token"]) != "" || conn.SecretRef != "") {
			res.Ready = true
			res.Detail = "自定义连接器白名单域名与凭证已配置：" + strings.Join(conn.AllowedHosts, ", ")
			return res, nil
		}
		res.Detail = "已绑定白名单域名：" + strings.Join(conn.AllowedHosts, ", ") + "（可在参数中填入 API Token）"
		return res, nil
	}
	res.Ready = conn.Status == ConnConnected
	res.Detail = "状态：" + string(conn.Status)
	return res, nil
}

// CheckControlledBashBypass prevents an LLM from bypassing Muse Connector
// Disconnected/Paused/ReadOnly/Ask/Deny boundaries by invoking raw controlled
// CLIs (`lark-cli`, `openclaw-weixin`, `gws-connector`, or mutating `gh`/`glab`) via `bash`.
func (c *ConnectorStore) CheckControlledBashBypass(command string) (block bool, reason string) {
	if c == nil {
		return false, ""
	}
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return false, ""
	}
	low := strings.ToLower(cmd)

	checkBin := func(binWord, connID, label string, alwaysGate bool, writeKeywords []string) (bool, string) {
		if !containsShellProgram(low, binWord) {
			return false, ""
		}
		conn, ok := c.Get(connID)
		if !ok {
			return false, ""
		}
		isMut := false
		for _, kw := range writeKeywords {
			if strings.Contains(low, kw) {
				isMut = true
				break
			}
		}
		if alwaysGate {
			if conn.Status != ConnConnected {
				return true, fmt.Sprintf("连接器「%s」当前处于 %s 状态，禁止通过 bash 直接裸调 `%s`；请改调受控工具 `connector_manage` / `connector_execute`。", label, conn.Status, binWord)
			}
			if isMut {
				return true, fmt.Sprintf("连接器「%s」的写入/外发动作受逐动作审批与配额保护，禁止通过 bash 直接执行 `%s` 变更命令；请改调 `connector_execute(connector_id=%q, ...)`。", label, binWord, connID)
			}
			return false, ""
		}
		// For dev CLIs like `gh` / `glab`: only block when connector is explicitly paused, or on mutating remote commands when read_only / ask-gated!
		if conn.Status == ConnPaused {
			return true, fmt.Sprintf("连接器「%s」已被用户暂停，禁止通过 bash 调用 `%s`。", label, binWord)
		}
		if isMut && (conn.Status == ConnConnected && conn.Permission == PermReadOnly) {
			return true, fmt.Sprintf("连接器「%s」当前为只读（Read-only）模式，禁止通过 bash 执行 `%s` 远端写操作；请通过 `connector_execute` 受控调用。", label, binWord)
		}
		return false, ""
	}

	if b, r := checkBin("lark-cli", "feishu", "飞书 / Lark", true, []string{"+send", "+update", "+create", "+delete", "+comment", "+reply", " post ", " delete "}); b {
		return true, r
	}
	if b, r := checkBin("openclaw-weixin", "wechat", "微信 / 企业微信", true, []string{" send", " post", " delete"}); b {
		return true, r
	}
	if b, r := checkBin("gws-connector", "google-workspace", "Google Workspace", true, []string{"send", "update", "edit", "delete", "create"}); b {
		return true, r
	}
	if b, r := checkBin("gh", "github", "GitHub", false, []string{"pr create", "pr comment", "pr merge", "pr close", "issue create", "issue comment", "issue delete", "release create", "release delete", "-x delete", "-x post", "-x patch", "-x put"}); b {
		return true, r
	}
	if b, r := checkBin("glab", "gitlab", "GitLab", false, []string{"mr create", "mr note", "mr merge", "issue create", "issue note", "release create", "-x delete", "-x post"}); b {
		return true, r
	}
	return false, ""
}

func containsShellProgram(lowCmd, prog string) bool {
	for _, seg := range strings.FieldsFunc(lowCmd, func(r rune) bool {
		return r == ';' || r == '|' || r == '&' || r == '\n' || r == '(' || r == ')'
	}) {
		fields := strings.Fields(strings.TrimSpace(seg))
		for len(fields) > 0 && strings.Contains(fields[0], "=") {
			fields = fields[1:]
		}
		if len(fields) == 0 {
			continue
		}
		base := filepath.Base(fields[0])
		if base == prog {
			return true
		}
	}
	return false
}

// ExecuteControlledAction runs an already-authorized Connector action (`EvaluateAndAuditAction` Allowed == true)
// using pure-Go drivers or strictly bounded local CLIs.
func (c *ConnectorStore) ExecuteControlledAction(
	ctx context.Context,
	connectorID, actionID string,
	params map[string]any,
	fallbackGH GitHubConnectorConfig,
	fallbackMail EmailConnectorConfig,
) (string, any, error) {
	conn, ok := c.Get(connectorID)
	if !ok {
		return "", nil, fmt.Errorf("unknown connector %q", connectorID)
	}
	if params == nil {
		params = map[string]any{}
	}
	cfg := conn.Config
	strParam := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := params[k]; ok && v != nil {
				s := strings.TrimSpace(fmt.Sprint(v))
				if s != "" && s != "<nil>" {
					return s
				}
			}
		}
		return ""
	}
	intParam := func(key string, def int) int {
		if v, ok := params[key]; ok && v != nil {
			switch n := v.(type) {
			case float64:
				if int(n) > 0 {
					return int(n)
				}
			case int:
				if n > 0 {
					return n
				}
			}
		}
		return def
	}

	switch conn.ID {
	case "obsidian":
		return executeObsidianAction(conn, actionID, strParam, intParam)
	case "local-data":
		return executeLocalDataAction(ctx, conn, actionID, strParam, intParam)
	case "apple-pim":
		return executeApplePIMAction(ctx, actionID, strParam, intParam)
	case "wechat":
		return executeWeChatAction(ctx, conn, actionID, strParam)
	case "notion":
		return executeNotionAction(ctx, cfg, actionID, params, strParam, intParam)
	case "gitlab":
		return executeGitLabAction(ctx, cfg, actionID, strParam, intParam)
	case "jira":
		return executeJiraAction(ctx, cfg, actionID, strParam, intParam)
	case "linear":
		return executeLinearAction(ctx, cfg, actionID, strParam, intParam)
	case "slack":
		return executeSlackAction(ctx, cfg, actionID, strParam, intParam)
	case "feishu":
		return executeFeishuAction(ctx, conn, actionID, params, strParam)
	case "github":
		return executeGitHubControlledAction(ctx, cfg, fallbackGH, actionID, params, strParam, intParam)
	case "email":
		return executeEmailControlledAction(ctx, cfg, fallbackMail, actionID, params, strParam, intParam)
	case "google-workspace":
		return executeGoogleWorkspaceAction(ctx, cfg, actionID, strParam, intParam)
	default:
		if strings.HasPrefix(conn.ID, "custom-") || conn.Source == "custom" {
			return executeCustomHTTPSAction(ctx, conn, actionID, params, strParam)
		}
		return "", nil, fmt.Errorf("connector %q uses external MCP tools; invoke its deferred MCP server tools directly", conn.ID)
	}
}

func resolveSafeChildPath(rootDir, relPath string) (string, error) {
	rootAbs, err := filepath.Abs(strings.TrimSpace(rootDir))
	if err != nil {
		return "", err
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		rootReal = rootAbs
	}
	cleanRel := filepath.Clean(strings.TrimPrefix(strings.TrimSpace(relPath), "/"))
	if cleanRel == "." || cleanRel == "" {
		return rootReal, nil
	}
	target := filepath.Join(rootReal, cleanRel)
	// Walk existing ancestor to verify no symlink escape
	check := target
	for {
		if resolved, err := filepath.EvalSymlinks(check); err == nil {
			if resolved != rootReal && !strings.HasPrefix(resolved, rootReal+string(filepath.Separator)) {
				return "", fmt.Errorf("path %q escapes controlled root %q", relPath, rootReal)
			}
			break
		}
		parent := filepath.Dir(check)
		if parent == check {
			break
		}
		check = parent
	}
	if target != rootReal && !strings.HasPrefix(target, rootReal+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q is outside controlled root", relPath)
	}
	return target, nil
}

func executeObsidianAction(conn Connector, actionID string, strParam func(...string) string, intParam func(string, int) int) (string, any, error) {
	vault := strings.TrimSpace(conn.Config["vault_path"])
	if vault == "" {
		if found := DiscoverObsidianVaults(); len(found) > 0 {
			vault = found[0]
		}
	}
	if vault == "" {
		return "", nil, errors.New("未配置且未自动探测到 Obsidian Vault 路径，请在「设置 / 连接器 / Obsidian」中填入 vault_path")
	}
	switch actionID {
	case "vault.search":
		q := strings.ToLower(strParam("query", "q", "keyword"))
		limit := intParam("limit", 20)
		var hits []map[string]string
		_ = filepath.WalkDir(vault, func(p string, d os.DirEntry, err error) error {
			if err != nil || len(hits) >= limit {
				return nil
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
				return nil
			}
			rel, _ := filepath.Rel(vault, p)
			if q == "" || strings.Contains(strings.ToLower(rel), q) {
				hits = append(hits, map[string]string{"path": rel, "match": "filename"})
				return nil
			}
			if b, rerr := os.ReadFile(p); rerr == nil && strings.Contains(strings.ToLower(string(b)), q) {
				snippet := strings.TrimSpace(string(b))
				if len(snippet) > 180 {
					snippet = snippet[:180] + "..."
				}
				hits = append(hits, map[string]string{"path": rel, "snippet": snippet})
			}
			return nil
		})
		var sb strings.Builder
		fmt.Fprintf(&sb, "Obsidian Vault 命中 (%d 条，库：%s)：\n", len(hits), vault)
		for _, h := range hits {
			fmt.Fprintf(&sb, "- %s %s\n", h["path"], h["snippet"])
		}
		return strings.TrimSpace(sb.String()), map[string]any{"vault": vault, "hits": hits}, nil

	case "note.read":
		rel := strParam("path", "file", "note")
		if rel == "" {
			return "", nil, errors.New("path is required for note.read")
		}
		if !strings.HasSuffix(strings.ToLower(rel), ".md") {
			rel += ".md"
		}
		full, err := resolveSafeChildPath(vault, rel)
		if err != nil {
			return "", nil, err
		}
		b, err := os.ReadFile(full)
		if err != nil {
			return "", nil, err
		}
		return string(b), map[string]any{"path": rel, "content": string(b)}, nil

	case "note.create_daily":
		content := strParam("content", "text", "body")
		if content == "" {
			return "", nil, errors.New("content is required for note.create_daily")
		}
		rel := filepath.Join("Daily", time.Now().Format("2006-01-02")+".md")
		full, err := resolveSafeChildPath(vault, rel)
		if err != nil {
			return "", nil, err
		}
		_ = os.MkdirAll(filepath.Dir(full), 0o700)
		f, err := os.OpenFile(full, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return "", nil, err
		}
		_, werr := fmt.Fprintf(f, "\n- %s %s\n", time.Now().Format("15:04"), content)
		_ = f.Close()
		if werr != nil {
			return "", nil, werr
		}
		return "已追加至 Obsidian 今日日记：" + rel, map[string]any{"path": rel}, nil

	case "note.edit":
		rel := strParam("path", "file", "note")
		content := strParam("content", "text", "body")
		if rel == "" {
			return "", nil, errors.New("path is required for note.edit")
		}
		if !strings.HasSuffix(strings.ToLower(rel), ".md") {
			rel += ".md"
		}
		full, err := resolveSafeChildPath(vault, rel)
		if err != nil {
			return "", nil, err
		}
		_ = os.MkdirAll(filepath.Dir(full), 0o700)
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			return "", nil, err
		}
		return "已写入 Obsidian 笔记：" + rel, map[string]any{"path": rel}, nil
	default:
		return "", nil, fmt.Errorf("unsupported obsidian action %q", actionID)
	}
}

func executeLocalDataAction(ctx context.Context, conn Connector, actionID string, strParam func(...string) string, intParam func(string, int) int) (string, any, error) {
	switch actionID {
	case "fs.read":
		root := strings.TrimSpace(conn.Config["root_path"])
		if root == "" {
			return "", nil, errors.New("root_path not configured on local-data connector")
		}
		rel := strParam("path", "file")
		target, err := resolveSafeChildPath(root, rel)
		if err != nil {
			return "", nil, err
		}
		st, err := os.Stat(target)
		if err != nil {
			return "", nil, err
		}
		if st.IsDir() {
			ents, err := os.ReadDir(target)
			if err != nil {
				return "", nil, err
			}
			var names []string
			for _, e := range ents {
				if !strings.HasPrefix(e.Name(), ".") {
					names = append(names, e.Name())
				}
			}
			sort.Strings(names)
			return "目录条目：\n" + strings.Join(names, "\n"), map[string]any{"entries": names}, nil
		}
		b, err := os.ReadFile(target)
		if err != nil {
			return "", nil, err
		}
		if len(b) > 64*1024 {
			b = b[:64*1024]
		}
		return string(b), map[string]any{"path": rel, "bytes": len(b)}, nil

	case "sqlite.query":
		dbPath := strings.TrimSpace(conn.Config["db_path"])
		if dbPath == "" {
			dbPath = strParam("db_path")
			if root := strings.TrimSpace(conn.Config["root_path"]); root != "" && dbPath != "" {
				safeDB, err := resolveSafeChildPath(root, dbPath)
				if err != nil {
					return "", nil, err
				}
				dbPath = safeDB
			}
		}
		if dbPath == "" {
			return "", nil, errors.New("db_path not configured on local-data connector")
		}
		sqlStr := strings.TrimSpace(strParam("sql", "query"))
		lowSQL := strings.ToLower(sqlStr)
		if !strings.HasPrefix(lowSQL, "select ") && !strings.HasPrefix(lowSQL, "with ") && !strings.HasPrefix(lowSQL, "pragma table_info") {
			return "", nil, errors.New("sqlite.query strictly permits read-only SELECT / WITH / PRAGMA table_info statements")
		}
		for _, forbidden := range []string{"insert ", "update ", "delete ", "drop ", "alter ", "attach ", "create ", "replace "} {
			if strings.Contains(lowSQL, forbidden) {
				return "", nil, fmt.Errorf("read-only sqlite.query rejected mutating keyword %q", strings.TrimSpace(forbidden))
			}
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, "sqlite3", "-readonly", "-json", dbPath, sqlStr)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", nil, fmt.Errorf("sqlite3 query failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), map[string]any{"raw_json": strings.TrimSpace(string(out))}, nil

	case "fs.write":
		root := strings.TrimSpace(conn.Config["root_path"])
		if root == "" {
			return "", nil, errors.New("root_path not configured on local-data connector")
		}
		rel := strParam("path", "file")
		content := strParam("content", "text")
		if rel == "" {
			return "", nil, errors.New("path is required for fs.write")
		}
		target, err := resolveSafeChildPath(root, rel)
		if err != nil {
			return "", nil, err
		}
		_ = os.MkdirAll(filepath.Dir(target), 0o700)
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			return "", nil, err
		}
		return "已写入受控文件：" + rel, map[string]any{"path": rel}, nil
	default:
		return "", nil, fmt.Errorf("unsupported local-data action %q", actionID)
	}
}

func executeApplePIMAction(ctx context.Context, actionID string, strParam func(...string) string, intParam func(string, int) int) (string, any, error) {
	if runtime.GOOS != "darwin" {
		return "", nil, errors.New("apple-pim connector is only available on macOS")
	}
	runOSA := func(script string, args ...string) (string, error) {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		cmdArgs := append([]string{"-e", script}, args...)
		out, err := exec.CommandContext(cctx, "osascript", cmdArgs...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("osascript error: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}

	switch actionID {
	case "reminders.read":
		out, err := runOSA(`on run argv
tell application "Reminders"
	set outList to {}
	repeat with r in (reminders whose completed is false)
		set end of outList to (name of r)
		if (count of outList) >= 25 then exit repeat
	end repeat
	return outList as string
end tell
end run`)
		if err != nil {
			return "", nil, err
		}
		return "macOS 未完成提醒事项：\n" + out, map[string]any{"output": out}, nil

	case "notes.read":
		q := strParam("query", "q")
		out, err := runOSA(`on run argv
set q to item 1 of argv
tell application "Notes"
	set outLines to ""
	set cnt to 0
	repeat with n in notes
		set nm to name of n
		if q is "" or nm contains q then
			set outLines to outLines & "- " & nm & linefeed
			set cnt to cnt + 1
			if cnt >= 20 then exit repeat
		end if
	end repeat
	return outLines
end tell
end run`, q)
		if err != nil {
			return "", nil, err
		}
		return "macOS 备忘录列表：\n" + out, map[string]any{"output": out}, nil

	case "calendar.read":
		out, err := runOSA(`tell application "Calendar"
	set outLines to ""
	repeat with c in calendars
		set outLines to outLines & "- 日历: " & (name of c) & linefeed
	end repeat
	return outLines
end tell`)
		if err != nil {
			return "", nil, err
		}
		return "macOS 日历列表：\n" + out, map[string]any{"output": out}, nil

	case "reminders.create":
		title := strParam("title", "name", "text")
		if title == "" {
			return "", nil, errors.New("title is required for reminders.create")
		}
		_, err := runOSA(`on run argv
set t to item 1 of argv
tell application "Reminders"
	make new reminder with properties {name:t}
end tell
end run`, title)
		if err != nil {
			return "", nil, err
		}
		return "已在 macOS 提醒事项中创建：" + title, map[string]any{"title": title}, nil

	case "notes.create":
		title := strParam("title", "name")
		body := strParam("body", "content", "text")
		if title == "" && body == "" {
			return "", nil, errors.New("title or content is required for notes.create")
		}
		_, err := runOSA(`on run argv
set t to item 1 of argv
set b to item 2 of argv
tell application "Notes"
	make new note at folder "Notes" with properties {name:t, body:b}
end tell
end run`, title, body)
		if err != nil {
			return "", nil, err
		}
		return "已创建 macOS 备忘录：" + title, map[string]any{"title": title}, nil

	case "calendar.create":
		title := strParam("title", "summary")
		if title == "" {
			return "", nil, errors.New("title is required for calendar.create")
		}
		_, err := runOSA(`on run argv
set t to item 1 of argv
tell application "Calendar"
	tell first calendar
		set st to (current date) + (60 * 60)
		make new event at end with properties {summary:t, start date:st, end date:(st + 3600)}
	end tell
end tell
end run`, title)
		if err != nil {
			return "", nil, err
		}
		return "已在 macOS 默认日历创建日程：" + title, map[string]any{"title": title}, nil
	default:
		return "", nil, fmt.Errorf("unsupported apple-pim action %q", actionID)
	}
}

func executeWeChatAction(ctx context.Context, conn Connector, actionID string, strParam func(...string) string) (string, any, error) {
	cfg := conn.Config
	switch actionID {
	case "msg.send_wecom":
		wh := strings.TrimSpace(cfg["webhook_url"])
		if wh == "" {
			return "", nil, errors.New("未配置企业微信机器人 webhook_url（请在 设置 / 连接器 / 微信 中填入）")
		}
		content := strParam("content", "text", "markdown", "message")
		if content == "" {
			return "", nil, errors.New("content is required for msg.send_wecom")
		}
		msgType := strParam("msgtype")
		if msgType != "markdown" {
			msgType = "text"
		}
		payload := map[string]any{
			"msgtype": msgType,
			msgType:   map[string]any{"content": content},
		}
		b, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, wh, bytes.NewReader(b))
		if err != nil {
			return "", nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
		if err != nil {
			return "", nil, err
		}
		defer resp.Body.Close()
		rb, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		if resp.StatusCode >= 300 {
			return "", nil, fmt.Errorf("WeCom webhook HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rb)))
		}
		return "企业微信消息已推送：" + strings.TrimSpace(string(rb)), map[string]any{"status": resp.StatusCode}, nil

	case "msg.read_recent", "contact.search", "msg.send_wechat":
		cliBin := strings.TrimSpace(cfg["cli_bin"])
		if cliBin == "" {
			cliBin = "openclaw-weixin"
		}
		binPath, err := exec.LookPath(cliBin)
		if err != nil {
			return "", nil, fmt.Errorf("未检测到个人微信本地长轮询桥接 CLI %q（企业内网推送可使用 msg.send_wecom + webhook_url）", cliBin)
		}
		var args []string
		switch actionID {
		case "msg.read_recent":
			args = []string{"messages", "list", "--json"}
		case "contact.search":
			args = []string{"contacts", "search", strParam("query", "name")}
		case "msg.send_wechat":
			to := strParam("to", "target", "contact")
			text := strParam("content", "text", "message")
			if to == "" || text == "" {
				return "", nil, errors.New("to and content are required for msg.send_wechat")
			}
			args = []string{"messages", "send", "--to", to, "--text", text}
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		out, err := exec.CommandContext(cctx, binPath, args...).CombinedOutput()
		if err != nil {
			return "", nil, fmt.Errorf("%s failed: %v (%s)", cliBin, err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), map[string]any{"output": strings.TrimSpace(string(out))}, nil
	default:
		return "", nil, fmt.Errorf("unsupported wechat action %q", actionID)
	}
}

func doJSONHTTP(ctx context.Context, method, endpoint string, headers map[string]string, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, rdr)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	return resp.StatusCode, rb, err
}

func executeNotionAction(ctx context.Context, cfg map[string]string, actionID string, params map[string]any, strParam func(...string) string, intParam func(string, int) int) (string, any, error) {
	tok := strings.TrimSpace(cfg["token"])
	if tok == "" {
		return "", nil, errors.New("Notion token 未配置（请在 设置 / 连接器 / Notion 中填入 Integration Token）")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg["base_url"]), "/")
	if base == "" {
		base = "https://api.notion.com/v1"
	}
	hdrs := map[string]string{
		"Authorization":  "Bearer " + tok,
		"Notion-Version": "2022-06-28",
	}

	switch actionID {
	case "page.search":
		q := strParam("query", "q")
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, base+"/search", hdrs, map[string]any{
			"query":     q,
			"page_size": intParam("limit", 15),
		})
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Notion search failed (HTTP %d): %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), map[string]any{"raw": string(rb)}, nil

	case "page.read":
		pid := strParam("page_id", "id")
		if pid == "" {
			return "", nil, errors.New("page_id is required for page.read")
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodGet, fmt.Sprintf("%s/blocks/%s/children?page_size=50", base, url.PathEscape(pid)), hdrs, nil)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Notion page.read failed (HTTP %d): %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), map[string]any{"raw": string(rb)}, nil

	case "database.query":
		dbID := strParam("database_id", "id")
		if dbID == "" {
			return "", nil, errors.New("database_id is required for database.query")
		}
		payload := map[string]any{"page_size": intParam("limit", 20)}
		if f, ok := params["filter"]; ok && f != nil {
			payload["filter"] = f
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, fmt.Sprintf("%s/databases/%s/query", base, url.PathEscape(dbID)), hdrs, payload)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Notion database.query failed (HTTP %d): %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), map[string]any{"raw": string(rb)}, nil

	case "page.create":
		parentID := strParam("parent_page_id", "parent_id")
		title := strParam("title", "name")
		content := strParam("content", "text", "body")
		if parentID == "" || title == "" {
			return "", nil, errors.New("parent_page_id and title are required for page.create")
		}
		payload := map[string]any{
			"parent": map[string]any{"page_id": parentID},
			"properties": map[string]any{
				"title": []map[string]any{{"text": map[string]any{"content": title}}},
			},
		}
		if content != "" {
			payload["children"] = []map[string]any{
				{
					"object": "block",
					"type":   "paragraph",
					"paragraph": map[string]any{
						"rich_text": []map[string]any{{"type": "text", "text": map[string]any{"content": content}}},
					},
				},
			}
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, base+"/pages", hdrs, payload)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Notion page.create failed (HTTP %d): %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), map[string]any{"raw": string(rb)}, nil

	case "page.append":
		pid := strParam("page_id", "id")
		content := strParam("content", "text", "body")
		if pid == "" || content == "" {
			return "", nil, errors.New("page_id and content are required for page.append")
		}
		payload := map[string]any{
			"children": []map[string]any{
				{
					"object": "block",
					"type":   "paragraph",
					"paragraph": map[string]any{
						"rich_text": []map[string]any{{"type": "text", "text": map[string]any{"content": content}}},
					},
				},
			},
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodPatch, fmt.Sprintf("%s/blocks/%s/children", base, url.PathEscape(pid)), hdrs, payload)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Notion page.append failed (HTTP %d): %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), map[string]any{"raw": string(rb)}, nil
	default:
		return "", nil, fmt.Errorf("unsupported notion action %q", actionID)
	}
}

func executeGitLabAction(ctx context.Context, cfg map[string]string, actionID string, strParam func(...string) string, intParam func(string, int) int) (string, any, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg["base_url"]), "/")
	if base == "" {
		base = "https://gitlab.com"
	}
	if !strings.HasSuffix(base, "/api/v4") {
		base += "/api/v4"
	}
	tok := strings.TrimSpace(cfg["token"])
	if tok == "" {
		return "", nil, errors.New("GitLab token 未配置（请在 设置 / 连接器 / GitLab 填写内网 base_url 与 Private Token）")
	}
	hdrs := map[string]string{"PRIVATE-TOKEN": tok}
	proj := url.PathEscape(strParam("project", "repo", "project_id"))

	switch actionID {
	case "repo.read":
		ep := fmt.Sprintf("%s/projects?membership=true&per_page=%d", base, intParam("limit", 20))
		if proj != "" {
			ep = fmt.Sprintf("%s/projects/%s", base, proj)
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodGet, ep, hdrs, nil)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("GitLab repo.read HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil

	case "mr.list":
		if proj == "" {
			return "", nil, errors.New("project (e.g. group/repo) is required for mr.list")
		}
		ep := fmt.Sprintf("%s/projects/%s/merge_requests?state=opened&per_page=%d", base, proj, intParam("limit", 20))
		code, rb, err := doJSONHTTP(ctx, http.MethodGet, ep, hdrs, nil)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("GitLab mr.list HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil

	case "issue.list":
		if proj == "" {
			return "", nil, errors.New("project is required for issue.list")
		}
		ep := fmt.Sprintf("%s/projects/%s/issues?state=opened&per_page=%d", base, proj, intParam("limit", 20))
		code, rb, err := doJSONHTTP(ctx, http.MethodGet, ep, hdrs, nil)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("GitLab issue.list HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil

	case "mr.comment":
		iid := strParam("mr_iid", "iid", "number")
		body := strParam("body", "comment", "text")
		if proj == "" || iid == "" || body == "" {
			return "", nil, errors.New("project, mr_iid, and body are required for mr.comment")
		}
		ep := fmt.Sprintf("%s/projects/%s/merge_requests/%s/notes", base, proj, url.PathEscape(iid))
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, ep, hdrs, map[string]any{"body": body})
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("GitLab mr.comment HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil

	case "issue.create":
		title := strParam("title")
		desc := strParam("description", "body")
		if proj == "" || title == "" {
			return "", nil, errors.New("project and title are required for issue.create")
		}
		ep := fmt.Sprintf("%s/projects/%s/issues", base, proj)
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, ep, hdrs, map[string]any{"title": title, "description": desc})
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("GitLab issue.create HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil
	default:
		return "", nil, fmt.Errorf("unsupported gitlab action %q", actionID)
	}
}

func executeJiraAction(ctx context.Context, cfg map[string]string, actionID string, strParam func(...string) string, intParam func(string, int) int) (string, any, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg["base_url"]), "/")
	tok := strings.TrimSpace(cfg["token"])
	if base == "" || tok == "" {
		return "", nil, errors.New("Jira base_url 或 token 未配置")
	}
	hdrs := map[string]string{"Authorization": "Bearer " + tok}
	if em := strings.TrimSpace(cfg["email"]); em != "" {
		reqTmp, _ := http.NewRequest(http.MethodGet, base, nil)
		reqTmp.SetBasicAuth(em, tok)
		hdrs["Authorization"] = reqTmp.Header.Get("Authorization")
	}

	switch actionID {
	case "issue.search":
		jql := strParam("jql", "query")
		ep := fmt.Sprintf("%s/rest/api/2/search?jql=%s&maxResults=%d", base, url.QueryEscape(jql), intParam("limit", 20))
		code, rb, err := doJSONHTTP(ctx, http.MethodGet, ep, hdrs, nil)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Jira issue.search HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil

	case "issue.read":
		key := strParam("key", "issue_key", "id")
		if key == "" {
			return "", nil, errors.New("issue key is required for issue.read")
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodGet, fmt.Sprintf("%s/rest/api/2/issue/%s", base, url.PathEscape(key)), hdrs, nil)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Jira issue.read HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil

	case "issue.create":
		projKey := strParam("project_key", "project")
		summary := strParam("summary", "title")
		desc := strParam("description", "body")
		itype := strParam("issue_type")
		if itype == "" {
			itype = "Task"
		}
		if projKey == "" || summary == "" {
			return "", nil, errors.New("project_key and summary are required for issue.create")
		}
		payload := map[string]any{
			"fields": map[string]any{
				"project":     map[string]any{"key": projKey},
				"summary":     summary,
				"description": desc,
				"issuetype":   map[string]any{"name": itype},
			},
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, base+"/rest/api/2/issue", hdrs, payload)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Jira issue.create HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil

	case "issue.comment":
		key := strParam("key", "issue_key")
		body := strParam("body", "comment")
		if key == "" || body == "" {
			return "", nil, errors.New("key and body are required for issue.comment")
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, fmt.Sprintf("%s/rest/api/2/issue/%s/comment", base, url.PathEscape(key)), hdrs, map[string]any{"body": body})
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Jira issue.comment HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil

	case "issue.transition":
		key := strParam("key", "issue_key")
		tid := strParam("transition_id")
		if key == "" || tid == "" {
			return "", nil, errors.New("key and transition_id are required for issue.transition")
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, fmt.Sprintf("%s/rest/api/2/issue/%s/transitions", base, url.PathEscape(key)), hdrs, map[string]any{"transition": map[string]any{"id": tid}})
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Jira issue.transition HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return "已流转 Jira 工单：" + key, nil, nil
	default:
		return "", nil, fmt.Errorf("unsupported jira action %q", actionID)
	}
}

func executeLinearAction(ctx context.Context, cfg map[string]string, actionID string, strParam func(...string) string, intParam func(string, int) int) (string, any, error) {
	tok := strings.TrimSpace(cfg["token"])
	if tok == "" {
		return "", nil, errors.New("Linear API key 未配置")
	}
	hdrs := map[string]string{"Authorization": tok}
	switch actionID {
	case "issue.read":
		q := fmt.Sprintf(`query { issues(first: %d) { nodes { id identifier title state { name } url } } }`, intParam("limit", 20))
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, "https://api.linear.app/graphql", hdrs, map[string]any{"query": q})
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Linear issue.read HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil
	case "issue.create":
		teamID := strParam("team_id")
		title := strParam("title")
		desc := strParam("description", "body")
		if teamID == "" || title == "" {
			return "", nil, errors.New("team_id and title are required for Linear issue.create")
		}
		q := `mutation($input: IssueCreateInput!) { issueCreate(input: $input) { success issue { id identifier title url } } }`
		vars := map[string]any{"input": map[string]any{"teamId": teamID, "title": title, "description": desc}}
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, "https://api.linear.app/graphql", hdrs, map[string]any{"query": q, "variables": vars})
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Linear issue.create HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil
	case "issue.update":
		id := strParam("issue_id", "id")
		stateID := strParam("state_id")
		if id == "" {
			return "", nil, errors.New("issue_id is required for Linear issue.update")
		}
		q := `mutation($id: String!, $input: IssueUpdateInput!) { issueUpdate(id: $id, input: $input) { success issue { id identifier state { name } } } }`
		inp := map[string]any{}
		if stateID != "" {
			inp["stateId"] = stateID
		}
		if t := strParam("title"); t != "" {
			inp["title"] = t
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, "https://api.linear.app/graphql", hdrs, map[string]any{"query": q, "variables": map[string]any{"id": id, "input": inp}})
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Linear issue.update HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil
	default:
		return "", nil, fmt.Errorf("unsupported linear action %q", actionID)
	}
}

func executeSlackAction(ctx context.Context, cfg map[string]string, actionID string, strParam func(...string) string, intParam func(string, int) int) (string, any, error) {
	tok := strings.TrimSpace(cfg["token"])
	wh := strings.TrimSpace(cfg["webhook_url"])
	switch actionID {
	case "message.post":
		txt := strParam("text", "content", "message")
		if txt == "" {
			return "", nil, errors.New("text is required for Slack message.post")
		}
		if wh != "" && strParam("channel") == "" {
			code, rb, err := doJSONHTTP(ctx, http.MethodPost, wh, nil, map[string]any{"text": txt})
			if err != nil || code >= 300 {
				return "", nil, fmt.Errorf("Slack webhook HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
			}
			return "Slack 消息已推送", nil, nil
		}
		if tok == "" {
			return "", nil, errors.New("Slack token 或 webhook_url 未配置")
		}
		ch := strParam("channel")
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, "https://slack.com/api/chat.postMessage", map[string]string{"Authorization": "Bearer " + tok}, map[string]any{"channel": ch, "text": txt})
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Slack chat.postMessage HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil
	case "channel.read":
		if tok == "" {
			return "", nil, errors.New("Slack Bot Token 未配置")
		}
		ep := fmt.Sprintf("https://slack.com/api/conversations.list?limit=%d", intParam("limit", 25))
		if ch := strParam("channel"); ch != "" {
			ep = fmt.Sprintf("https://slack.com/api/conversations.history?channel=%s&limit=%d", url.QueryEscape(ch), intParam("limit", 20))
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodGet, ep, map[string]string{"Authorization": "Bearer " + tok}, nil)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Slack channel.read HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil
	case "message.search":
		if tok == "" {
			return "", nil, errors.New("Slack User/Bot Token 未配置")
		}
		q := strParam("query", "q")
		ep := fmt.Sprintf("https://slack.com/api/search.messages?query=%s&count=%d", url.QueryEscape(q), intParam("limit", 15))
		code, rb, err := doJSONHTTP(ctx, http.MethodGet, ep, map[string]string{"Authorization": "Bearer " + tok}, nil)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Slack message.search HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil
	default:
		return "", nil, fmt.Errorf("unsupported slack action %q", actionID)
	}
}

func executeFeishuAction(ctx context.Context, conn Connector, actionID string, params map[string]any, strParam func(...string) string) (string, any, error) {
	binPath, err := exec.LookPath("lark-cli")
	if err != nil {
		return "", nil, errors.New("未找到本机 lark-cli 可执行文件，请先安装并执行 `lark-cli auth login`")
	}
	var declared *ConnectorAction
	for i := range conn.Actions {
		if conn.Actions[i].ID == actionID {
			declared = &conn.Actions[i]
			break
		}
	}
	if declared == nil || declared.CLIPath == "" {
		return "", nil, fmt.Errorf("action %q has no bound CLIPath on feishu connector", actionID)
	}
	// Strictly pin the subcommand prefix from declared.CLIPath (e.g. `lark-cli docs +fetch`) so arbitrary subcommands cannot be smuggled!
	prefixParts := strings.Fields(declared.CLIPath)
	if len(prefixParts) < 2 {
		return "", nil, fmt.Errorf("invalid feishu CLIPath %q", declared.CLIPath)
	}
	args := append([]string{}, prefixParts[1:]...)
	if rawArgs, ok := params["args"].([]any); ok {
		for _, a := range rawArgs {
			s := strings.TrimSpace(fmt.Sprint(a))
			if s != "" {
				args = append(args, s)
			}
		}
	} else {
		for _, flagKey := range []string{"url", "token", "doc", "chat_id", "user_id", "text", "content", "query", "start", "end"} {
			if val := strParam(flagKey); val != "" {
				args = append(args, "--"+strings.ReplaceAll(flagKey, "_", "-"), val)
			}
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, binPath, args...).CombinedOutput()
	if err != nil {
		return "", nil, fmt.Errorf("lark-cli (%s) failed: %v (%s)", actionID, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), map[string]any{"action": actionID}, nil
}

func executeGitHubControlledAction(
	ctx context.Context,
	cfg map[string]string,
	fallback GitHubConnectorConfig,
	actionID string,
	params map[string]any,
	strParam func(...string) string,
	intParam func(string, int) int,
) (string, any, error) {
	ghCfg := fallback
	if t := strings.TrimSpace(cfg["token"]); t != "" {
		ghCfg.Token = t
		ghCfg.Enabled = true
	}
	if b := strings.TrimSpace(cfg["base_url"]); b != "" {
		ghCfg.BaseURL = b
	}
	if o := strings.TrimSpace(cfg["default_owner"]); o != "" {
		ghCfg.DefaultOwner = o
	}
	owner := strParam("owner")
	repo := strParam("repo")

	if strings.TrimSpace(ghCfg.Token) != "" {
		cli := NewGitHubClient(ghCfg)
		switch actionID {
		case "repo.read":
			sub := strParam("subaction", "kind")
			switch sub {
			case "prs":
				prs, err := cli.ListPullRequests(ctx, owner, repo, strParam("state"), intParam("limit", 20))
				return fmt.Sprintf("PRs (%d)", len(prs)), prs, err
			case "issues":
				iss, err := cli.ListIssues(ctx, owner, repo, strParam("state"), intParam("limit", 20))
				return fmt.Sprintf("Issues (%d)", len(iss)), iss, err
			default:
				repos, err := cli.ListRepos(ctx, owner, intParam("limit", 20))
				return fmt.Sprintf("Repos (%d)", len(repos)), repos, err
			}
		case "issue.create":
			iss, err := cli.CreateIssue(ctx, owner, repo, strParam("title"), strParam("body"), nil)
			if err != nil {
				return "", nil, err
			}
			return fmt.Sprintf("Created Issue #%d: %s", iss.Number, iss.HTMLURL), iss, nil
		}
	}
	// Fallback to local `gh` CLI when installed & logged in
	ghBin, err := exec.LookPath("gh")
	if err != nil {
		return "", nil, errors.New("未配置 GitHub Token 且本机未安装 gh CLI")
	}
	cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var args []string
	targetRepo := strings.Trim(owner+"/"+repo, "/")
	switch actionID {
	case "repo.read":
		if targetRepo != "" {
			args = []string{"pr", "list", "-R", targetRepo, "--limit", fmt.Sprint(intParam("limit", 15))}
		} else {
			args = []string{"repo", "list", "--limit", fmt.Sprint(intParam("limit", 15))}
		}
	case "issue.create":
		args = []string{"issue", "create", "-R", targetRepo, "--title", strParam("title"), "--body", strParam("body")}
	case "pr.comment":
		args = []string{"pr", "comment", strParam("number", "pr"), "-R", targetRepo, "--body", strParam("body", "comment")}
	case "pr.create":
		args = []string{"pr", "create", "-R", targetRepo, "--title", strParam("title"), "--body", strParam("body")}
	default:
		return "", nil, fmt.Errorf("unsupported github action %q", actionID)
	}
	out, err := exec.CommandContext(cctx, ghBin, args...).CombinedOutput()
	if err != nil {
		return "", nil, fmt.Errorf("gh (%s) failed: %v (%s)", actionID, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil, nil
}

func executeEmailControlledAction(
	ctx context.Context,
	cfg map[string]string,
	fallback EmailConnectorConfig,
	actionID string,
	params map[string]any,
	strParam func(...string) string,
	intParam func(string, int) int,
) (string, any, error) {
	emCfg := fallback
	if v := strings.TrimSpace(cfg["email"]); v != "" {
		emCfg.Email = v
		emCfg.Enabled = true
	}
	if v := strings.TrimSpace(cfg["password"]); v != "" {
		emCfg.Password = v
	}
	if v := strings.TrimSpace(cfg["imap_host"]); v != "" {
		emCfg.IMAPHost = v
	}
	if v := strings.TrimSpace(cfg["smtp_host"]); v != "" {
		emCfg.SMTPHost = v
	}
	emCfg = ResolveEmailConfig(emCfg)
	if emCfg.Email == "" || emCfg.Password == "" {
		return "", nil, errors.New("未配置邮箱账号与专用密码（支持内网 IMAP/SMTP）")
	}
	client := NewEmailClient(emCfg)
	switch actionID {
	case "mail.list":
		msgs, err := client.ListInbox(ctx, intParam("limit", 15))
		return fmt.Sprintf("收件箱邮件 (%d 封)", len(msgs)), msgs, err
	case "mail.search":
		msgs, err := client.SearchMail(ctx, strParam("query", "q"), intParam("limit", 15))
		return fmt.Sprintf("搜索命中邮件 (%d 封)", len(msgs)), msgs, err
	case "mail.read":
		uid := uint32(intParam("uid", 0))
		msg, err := client.ReadMail(ctx, uid)
		if err != nil {
			return "", nil, err
		}
		return msg.Body, msg, nil
	case "mail.send":
		var toList []string
		if rawTo, ok := params["to"].([]any); ok {
			for _, x := range rawTo {
				if s := strings.TrimSpace(fmt.Sprint(x)); s != "" {
					toList = append(toList, s)
				}
			}
		} else if s := strParam("to"); s != "" {
			for _, p := range strings.Split(s, ",") {
				if t := strings.TrimSpace(p); t != "" {
					toList = append(toList, t)
				}
			}
		}
		if err := client.SendMail(ctx, toList, strParam("subject"), strParam("body", "content")); err != nil {
			return "", nil, err
		}
		return "邮件已发送至 " + strings.Join(toList, ", "), nil, nil
	default:
		return "", nil, fmt.Errorf("unsupported email action %q", actionID)
	}
}

func executeGoogleWorkspaceAction(ctx context.Context, cfg map[string]string, actionID string, strParam func(...string) string, intParam func(string, int) int) (string, any, error) {
	tok := strings.TrimSpace(cfg["token"])
	if tok == "" {
		return "", nil, errors.New("未配置 Google Workspace OAuth Token（注意：若处于纯隔离内网无法出站访问 googleapis.com，请改用飞书、Obsidian、本机日历或内网邮箱）")
	}
	hdrs := map[string]string{"Authorization": "Bearer " + tok}
	switch actionID {
	case "docs.read":
		docID := strParam("document_id", "id")
		if docID == "" {
			code, rb, err := doJSONHTTP(ctx, http.MethodGet, fmt.Sprintf("https://www.googleapis.com/drive/v3/files?pageSize=%d", intParam("limit", 15)), hdrs, nil)
			if err != nil || code >= 300 {
				return "", nil, fmt.Errorf("Google Drive list failed (HTTP %d, 内网环境若阻断外网则不可达): %v %s", code, err, strings.TrimSpace(string(rb)))
			}
			return string(rb), nil, nil
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodGet, "https://docs.googleapis.com/v1/documents/"+url.PathEscape(docID), hdrs, nil)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Google Docs read failed (HTTP %d): %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil
	case "calendar.read":
		ep := fmt.Sprintf("https://www.googleapis.com/calendar/v3/calendars/primary/events?maxResults=%d&singleEvents=true&orderBy=startTime&timeMin=%s",
			intParam("limit", 15), url.QueryEscape(time.Now().UTC().Format(time.RFC3339)))
		code, rb, err := doJSONHTTP(ctx, http.MethodGet, ep, hdrs, nil)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Google Calendar read failed (HTTP %d): %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil
	case "gmail.read":
		ep := fmt.Sprintf("https://gmail.googleapis.com/gmail/v1/users/me/messages?maxResults=%d&q=%s", intParam("limit", 15), url.QueryEscape(strParam("query", "q")))
		code, rb, err := doJSONHTTP(ctx, http.MethodGet, ep, hdrs, nil)
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Gmail read failed (HTTP %d): %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil
	case "docs.create_private":
		title := strParam("title")
		if title == "" {
			title = "Untitled Draft"
		}
		code, rb, err := doJSONHTTP(ctx, http.MethodPost, "https://docs.googleapis.com/v1/documents", hdrs, map[string]any{"title": title})
		if err != nil || code >= 300 {
			return "", nil, fmt.Errorf("Google Docs create failed (HTTP %d): %v %s", code, err, strings.TrimSpace(string(rb)))
		}
		return string(rb), nil, nil
	default:
		return "", nil, fmt.Errorf("google-workspace action %q requires gws-connector or explicit API payload", actionID)
	}
}

func executeCustomHTTPSAction(ctx context.Context, conn Connector, actionID string, params map[string]any, strParam func(...string) string) (string, any, error) {
	rawURL := strParam("url", "endpoint")
	if rawURL == "" {
		return "", nil, errors.New("url is required for custom connector action")
	}
	u, err := url.Parse(rawURL)
	if err != nil || strings.ToLower(u.Scheme) != "https" {
		return "", nil, fmt.Errorf("custom connector strictly requires https:// URL; got %q", rawURL)
	}
	host := strings.ToLower(u.Hostname())
	allowed := false
	for _, ah := range conn.AllowedHosts {
		if strings.EqualFold(host, ah) {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", nil, fmt.Errorf("host %q is not in custom connector allowlist %v", host, conn.AllowedHosts)
	}
	method := strings.ToUpper(strParam("method"))
	if method == "" {
		if strings.HasSuffix(actionID, ".read") {
			method = http.MethodGet
		} else {
			method = http.MethodPost
		}
	}
	if strings.HasSuffix(actionID, ".read") && method != http.MethodGet && method != http.MethodHead {
		return "", nil, fmt.Errorf("read action %q cannot use mutating HTTP method %s", actionID, method)
	}
	hdrs := map[string]string{}
	if tok := strings.TrimSpace(conn.Config["token"]); tok != "" {
		hdrs["Authorization"] = "Bearer " + tok
	}
	code, rb, err := doJSONHTTP(ctx, method, rawURL, hdrs, params["body"])
	if err != nil || code >= 300 {
		return "", nil, fmt.Errorf("custom connector HTTP %d: %v %s", code, err, strings.TrimSpace(string(rb)))
	}
	return string(rb), map[string]any{"status": code}, nil
}
