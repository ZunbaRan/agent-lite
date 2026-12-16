# 星卡记忆 · MindDeck

在 Agent Lite 中打开「星卡复习台」，从两张迎新卡开始。先尝试回忆，再点卡片或按空格翻面。用 **1 忘记、3 困难、4 良好、5 熟练** 评分。切换到「制卡」可手写问答，或用主题、笔记一次生成 3 至 5 张卡。「卡组」支持按组筛选、搜索、展开核对答案和删除。

## 构建与安装

需要 Go 1.22 或更新版本、POSIX shell 和 zip。进入 `app/examples/modules/mind-deck/` 后执行下面这一条命令。它按当前 Go 目标平台编译，并将运行所需文件打包到当前目录。

```sh
platform="$(go env GOOS)-$(go env GOARCH)" && bin="backend/$platform/mind-deck$(go env GOEXE)" && (cd backend && CGO_ENABLED=0 go build -trimpath -o "../$bin" .) && zip -q -X "mind-deck-1.0.0-$platform.almod" module.json SKILL.md README.md web/index.html web/panel.html web/style.css "$bin"
```

清单支持 darwin-arm64、darwin-amd64、linux-amd64 和 windows-amd64。每个包只含对应平台的可执行文件。跨平台打包时先导出相应的 `GOOS` 和 `GOARCH`。

在 Agent Lite 0.8.0 或更高版本的模块管理页导入匹配平台的 `.almod`。本地后端需要允许本机执行。AI 制卡需要模型权限和已配置的宿主 Provider。建立「知识记忆项目」后，详情面板会显示当前项目名、全库待复习数量和最近三张卡片。

## 复习和数据

- 卡库在本模块各项目间共享。首次启动创建两张示例，主动删空后不会恢复。每次变更通过同目录临时文件和重命名提交到宿主分配的 `cards.json`，上限 20 MiB。
- 新卡立即待复习。SM-2 初始易度为 2.5，最低 1.3。评分达到 3 分时，头两次成功间隔为 1 天、6 天，之后按上次间隔乘原易度四舍五入，最长 36,500 天。低于 3 分从次日重新开始。连续成功三次标为已掌握，仍按期复习。到期日以本地零点为界，今日待复习包含逾期卡片。
- 只有 AI 制卡会把输入发送到宿主模型。Sidecar 通过 `POST /v1/llm/chat` 请求结构化输出，校验整批后再保存。模型回答可能有误，请在卡组中核对。顶部剩余额度取自宿主 `llm.usage()`。

## 后端与测试

后端为独立 Go 模块，只依赖标准库。宿主通过 stdin 传入含 `data_dir`、`host_url`、`module_token` 和 `reverse_token` 的 JSON 初始化帧。设置 `AGENTLITE_DATA_DIR` 时直接采用环境变量配置，其余三项分别为 `AGENTLITE_HOST_URL`、`AGENTLITE_MODULE_TOKEN`、`AGENTLITE_REVERSE_TOKEN`。标准输出只写一行 http-v1 握手。配置反向令牌后，健康检查、动作和关闭接口均要求该令牌。

WebView 与对话共用清单的五个动作。返回体含 `ok`、成功时的 `data` 或失败时的 `message`。大卡库的 `list_cards` 结果按最近添加的批次优先返回，若包含 `next_offset` 则以该值继续传入 `offset`。工作台会自动读取后续批次。

```sh
(cd backend && go test -race -v ./... && go build)
(cd ../../.. && go test ./internal/modules -run TestManifest)
```
