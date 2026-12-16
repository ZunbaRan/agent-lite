# Agent Lite Module 开发者指南（v2）

Agent Lite **Modules** 支持动态下载、安装与热加载（最多重启一次客户端兜底），无需修改主 App 二进制，也不会影响 macOS 签名与 TCC 权限。

---

## 1. 模块包结构（`.almod` / `.zip` / 目录）

`.almod` 本质是标准 ZIP 归档（也可直接本地导入未打包目录）：

```text
my-module.almod
├── module.json          # 必需：模块清单（schema_version: 2）
├── SKILL.md             # 可选：教 Agent Lite 如何调用本模块的指令
├── icon.png             # 可选：图标
└── web/                 # 可选：前端静态产物（支持任意框架构建后的 HTML/CSS/JS）
    ├── index.html       # Board 专属页 & 悬浮卡片入口
    └── panel.html       # Project 详情页业务面板入口
```

---

## 2. `module.json` v2 清单示例

```json
{
  "schema_version": 2,
  "id": "smart-translator",
  "name": "灵犀译馆",
  "version": "1.0.0",
  "min_host_version": "0.8.0",
  "description": "流式双语翻译、术语沉淀与多语项目面板",
  "author": "Your Name",
  "seed": "teal",
  "permissions": {
    "llm": {
      "tiers": ["fast", "default"],
      "max_output_tokens": 1024,
      "daily_token_limit": 50000
    },
    "storage": { "max_mb": 10 },
    "project_read": { "scope": "current" }
  },
  "pages": [
    {
      "id": "studio",
      "title": "双语译馆",
      "subtitle": "流式直调本体模型",
      "entry": "web/index.html",
      "board": true,
      "surface": { "enabled": true, "width": 620, "height": 520 }
    }
  ],
  "project_categories": [
    {
      "id": "translation",
      "label": "多语翻译项目",
      "description": "术语表、双语对照与校对工作区",
      "sort_order": 30
    }
  ],
  "project_panels": [
    {
      "id": "glossary",
      "slot": "project.businessPanel",
      "categories": ["translation"],
      "entry": "web/panel.html",
      "height": 340,
      "scroll_to_container": true
    }
  ],
  "actions": [
    {
      "name": "translate_text",
      "description": "翻译或润色指定文本",
      "handler": "llm",
      "llm_prompt": "你是专业双语译者，请输出准确自然的译文。",
      "params_hint": "{\"text\":\"Hello world\"}",
      "read_only": true,
      "expose_to_agent": true
    },
    {
      "name": "glossary_kv",
      "description": "读写模块隔离的术语库 KV",
      "handler": "storage",
      "params_hint": "{\"op\":\"list|get|set|delete\",\"key\":\"term\",\"value\":\"...\"}",
      "read_only": false,
      "expose_to_agent": true
    }
  ],
  "skill": {
    "name": "smart-translator",
    "entry": "SKILL.md"
  }
}
```

### 命名与安全规范
- `id` 必须匹配 `^[a-z0-9][a-z0-9-]{0,62}$`，不能与内置模块 ID 冲突。
- v2 的 `project_categories` 与 `project_panels.categories` 会在加载时自动命名空间化为 `<module_id>.<cat_id>`，防止跨模块冲突。
- Agent Lite 仅通过 `module_control` 调用 `actions` 中显式声明的操作，并经由 `skill_read("module:<id>")` 读取 `SKILL.md`；`modules/` 与 `modules_data/` 全程受防篡改守卫保护。

---

## 3. 前端 WebView SDK（`window.AgentLite`）

宿主托管静态 HTML 时会自动注入 `/_sdk/agentlite-sdk.js` 并在页面就绪后交付按实例隔离的内存会话 Token（不出现在 URL 或 `localStorage` 中），同时自动将当前 MD3E 主题同步到 CSS 变量（`--al-canvas`、`--al-surface`、`--al-card`、`--al-ink`、`--al-ink2`、`--al-accent`、`--al-border` 等）：

```js
// 1. 监听明暗主题切换
window.AgentLite.onThemeChange((theme) => {
  document.documentElement.dataset.mode = theme.mode;
});

// 2. 流式调用 Agent Lite 本体 LLM Provider（复用用户已配置模型，绝不暴露 API Key）
for await (const ev of window.AgentLite.llm.stream({
  tier: "fast", // "fast" | "default" | "quality"
  system: "你是资深双语编辑。",
  messages: [{ role: "user", content: "将以下段落译为自然英文..." }],
  max_output_tokens: 512,
})) {
  if (ev.type === "delta") outputEl.textContent += ev.text;
  if (ev.type === "done") console.log("usage:", ev.usage);
}

// 3. 查询今日 Token 配额与剩余额度
const usage = await window.AgentLite.llm.usage();

// 4. 读写模块私有 KV 存储（隔离在 modules_data/<id>/kv.json）
await window.AgentLite.storage.set("glossary:k8s", { zh: "容器编排平台" });
const item = await window.AgentLite.storage.get("glossary:k8s");

// 5. 调用模块自身声明的 Action 或读取当前项目安全 DTO（需 project_read 权限）
const res = await window.AgentLite.actions.call("translate_text", { text: "你好" });
const project = await window.AgentLite.project.current();

// 6. 打开模块 Board 页或弹出桌面悬浮卡片
await window.AgentLite.ui.openPage("studio");
await window.AgentLite.ui.openSurface("studio");
```

---

## 4. Sidecar 独立后端协议（v2 全栈模块）

除纯静态 WebView 模块（如 `app/examples/modules/smart-translator`）外，模块还可携带独立编译的本地后端可执行文件（如 `app/examples/modules/mind-deck`）：

1. **`module.json` 声明**：
   - 在 `permissions` 中声明 `"native_execution": true`（客户端会在安装与权限页向用户展示高风险开关，未显式授权前不会拉起进程）。
   - 在 `backend` 中声明：
     ```json
     "backend": {
       "type": "sidecar",
       "protocol": "http-v1",
       "activation": "on_demand",
       "executables": {
         "darwin-arm64": "backend/darwin-arm64/my-mod",
         "darwin-amd64": "backend/darwin-amd64/my-mod",
         "windows-amd64": "backend/windows-amd64/my-mod.exe"
       }
     }
     ```
   - 在 `actions[]` 中将动作的 `handler` 设为 `"sidecar"`。
2. **启动握手与最小环境**：
   - 宿主以最小环境变量白名单拉起进程（`HOME` 隔离指向 `modules_data/<id>`，绝不泄露宿主 API Key），并通过环境变量及 stdin 单行 JSON 传入 `AGENTLITE_MODULE_ID`、`AGENTLITE_DATA_DIR`、`AGENTLITE_HOST_URL`、`AGENTLITE_MODULE_TOKEN`、`AGENTLITE_REVERSE_TOKEN`。
   - Sidecar 自行绑定 `127.0.0.1:0` 后向 stdout 打印一行 JSON 握手：`{"ready":true,"port":12345,"protocol":"http-v1"}`。
   - Sidecar 需实现 `GET /healthz`、`POST /actions/{name}`、`POST /shutdown`，并校验请求头 `Authorization: Bearer <AGENTLITE_REVERSE_TOKEN>`。
3. **Sidecar 反调 Agent Lite 本体 LLM Provider**：
   - Sidecar 后端可直接向 `POST <AGENTLITE_HOST_URL>/v1/llm/chat` 携带 `Authorization: Bearer <AGENTLITE_MODULE_TOKEN>` 发起推理（支持普通完成、SSE 流式和 `response_format: {"type":"json_object"}`），共享用户的模型配置与每日额度配额，完整参考 `app/examples/modules/mind-deck/backend/main.go`。

---

## 5. 打包与发布静态 Marketplace 源

### 打包 `.almod` 并生成 SHA256
```bash
cd app/examples/modules/smart-translator
zip -r ../smart-translator-1.0.0.almod .
shasum -a 256 ../smart-translator-1.0.0.almod
```

### 静态 `registry.json` 格式
可托管在 GitHub Pages / GitHub Releases / 任意静态 HTTPS 服务器（本地测试也支持 `file://`）：

```json
{
  "schema_version": 1,
  "registry_id": "my-community-registry",
  "revision": 1,
  "modules": [
    {
      "id": "smart-translator",
      "name": "灵犀译馆",
      "author": "Agent Lite Team",
      "description": "流式双语翻译、术语沉淀与多语项目面板",
      "tags": ["translation", "llm", "productivity"],
      "min_host_version": "0.8.0",
      "latest_version": "1.0.0",
      "releases": [
        {
          "version": "1.0.0",
          "min_host_version": "0.8.0",
          "platform": "any",
          "url": "https://example.com/releases/smart-translator-1.0.0.almod",
          "sha256": "<64-hex-sha256>",
          "permissions": ["llm", "storage", "project_read"]
        }
      ]
    }
  ]
}
```

用户在客户端打开 **扩展 → Modules → 来源管理** 添加该 `registry.json` 地址，即可在 **商店 Marketplace** 中搜索并一键安装。
