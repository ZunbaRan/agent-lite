package imbridge

// WeChatConfig configures the pure-Go WeChat official iLink QR Bot channel
// (https://ilinkai.weixin.qq.com). Credentials obtained from QR scan are stored
// in a 0600 file inside CredentialsPath (or <agentDir>/channels/weixin_credentials.json).
type WeChatConfig struct {
	Enabled         bool     `json:"enabled"`
	AllowedUserIDs  []string `json:"allowed_user_ids,omitempty"`
	CredentialsPath string   `json:"credentials_path,omitempty"`
	BaseURL         string   `json:"base_url,omitempty"`
}

// DingTalkConfig configures the pure-Go DingTalk Stream Mode WebSocket bot channel.
type DingTalkConfig struct {
	Enabled        bool     `json:"enabled"`
	ClientID       string   `json:"client_id,omitempty"`
	ClientSecret   string   `json:"client_secret,omitempty"`
	AllowedUserIDs []string `json:"allowed_user_ids,omitempty"`
	AllowedChatIDs []string `json:"allowed_chat_ids,omitempty"`
	APIBase        string   `json:"api_base,omitempty"`
}

// DiscordConfig configures the pure-Go Discord Gateway v10 WebSocket + REST bot channel.
type DiscordConfig struct {
	Enabled           bool     `json:"enabled"`
	BotToken          string   `json:"bot_token,omitempty"`
	AllowedUserIDs    []string `json:"allowed_user_ids,omitempty"`
	AllowedGuildIDs   []string `json:"allowed_guild_ids,omitempty"`
	AllowedChannelIDs []string `json:"allowed_channel_ids,omitempty"`
	GatewayURL        string   `json:"gateway_url,omitempty"`
	APIBase           string   `json:"api_base,omitempty"`
}

// EmailChannelConfig configures the pure-Go IMAP IDLE + SMTP conversational email channel
// with auto-reply loop prevention, sender allowlists, and EN/ZH/Outlook quote stripping.
type EmailChannelConfig struct {
	Enabled        bool     `json:"enabled"`
	Email          string   `json:"email,omitempty"`
	Password       string   `json:"password,omitempty"`
	DisplayName    string   `json:"display_name,omitempty"`
	IMAPHost       string   `json:"imap_host,omitempty"`
	IMAPPort       int      `json:"imap_port,omitempty"`
	SMTPHost       string   `json:"smtp_host,omitempty"`
	SMTPPort       int      `json:"smtp_port,omitempty"`
	Mailbox        string   `json:"mailbox,omitempty"` // default "INBOX"
	AllowedSenders []string `json:"allowed_senders,omitempty"`
	AutoReply      bool     `json:"auto_reply,omitempty"` // false = require confirmation / triage inbox; true = automatic SMTP reply to allowed senders
	StatePath      string   `json:"state_path,omitempty"`
}
