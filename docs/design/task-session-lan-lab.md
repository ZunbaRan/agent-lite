# 协作会话三机联调

[返回协作会话设计](task-session.md)

## 链路和边界

三台机器各运行一份带 `lanlab` 构建标签的 Agent Lite 桌面测试进程。每份使用独立的临时工作区和新身份。界面由项目自带的 MyGo 测试器渲染，调用真实的项目、会话、网络和执行逻辑。用 SSH 分发测试程序和临时邀请，任务状态通过 Agent Lite 自己的局域网服务传递。

| 设备 | 身份 | 验证内容 |
| --- | --- | --- |
| Mac mini | 小陈，局域网项目托管者 | 创建临时项目并邀请两位成员，验证托管者没有默认的受限会话读取权。先被排除，随后获得只读权限，最后被移除 |
| 本机 Mac | 小林，发起人和执行者 | 创建仅小林和小周可见的会话，调用本机 Pi 提供的模型，写交接说明，指定负责人，转交和收回 AI 控制，发布两版条款 |
| Windows 11 | 小周，负责人和临时控制人 | 从交接说明生成草稿，发指令，读取实时步骤，归还控制，第二次授权后读取预览，关联 v2 并对比 v1，发起停止，重新连接并验证旧授权失效 |

真实模型仅收到合成项目内容。测试启动器禁用工具、扩展和 MCP。不要把客户材料放入测试。运行会使用配置的模型额度。三台设备的日常客户端、已有工作区和常驻团队服务器都无需升级。截图是测试渲染结果，不用于判定 Windows 桌面合成、输入法焦点或实际 150% 缩放。真实工具审批与物理网络中断不在本次验证范围内。

## 复跑

使用本机的 `lan-multi-host-lab` 技能、已配置免密 SSH 的测试机、可用的 Pi 模型及项目构建依赖。脚本从仓库根目录运行。下面两个主机变量应取自本机技能中的授权目标，日志不应记录邀请链接或模型凭据。

```bash
export AGENT_LITE_MINI_HOST='测试账号@Mac-mini地址'
export AGENT_LITE_WIN_HOST='测试账号@Windows地址'
export AL_LAB_PROVIDER='deepseek'
export AL_LAB_MODEL='deepseek-v4-flash'
./scripts/test-collab-lan.sh
```

- [联调脚本](../../scripts/test-collab-lan.sh) 在本地交叉编译测试程序，调用技能的 `mini-sh` 和 `win-ps`，将两份程序分发到唯一临时目录。退出时清理这次创建的远程文件，保留本地 `app/build/collab-lab/round.*/` 内的三个日志和界面截图。
- [三角色测试](../../app/internal/shell/task_session_lanlab_test.go) 先验证项目卡可见、不泄露会话分工。第一轮只共享步骤，第二轮打开预览，追问时省略建议天数，验证同一线程仍然记得 15 日。只有符合指定条款的模型输出才能发布为 v2。第三轮在运行中由 Windows 请求停止。
- 断开测试客户端的事件连接和项目连接，保留本机副本。重连后检查轮次没有重复、v2 仍然指向原版本、旧授权不能执行。只读成员能看已授权内容，不能留言和发指令。撤权后已打开的面板要清除原内容。
- 到期测试重新授权后，借助[测试时钟](../../app/internal/serve/clock_lanlab.go)让隔离的服务进程向前走 31 分钟，再检查服务端拒绝过期指令、两个客户端撤下控制状态、负责人仍保留。设备时钟和正式构建不受影响。

## Windows 回归

Windows 上并发读取和替换 `_meta/replica.json` 曾出现拒绝访问，投递带预览的回执时也观察到项目所属服务器暂时无法解析。修复后让来源文件的读取和更新互斥，并在文件损坏时阻止请求误投主服务器。断线重试仍只补报状态，不在磁盘保存正文。

```bash
LAB="$HOME/.agents/skills/lan-multi-host-lab/scripts/lan-lab.sh"
"$LAB" win-test ./internal/project '^Test(TaskSession|SessionRoute)'
"$LAB" win-test ./internal/serve '^TestTaskSession'
"$LAB" win-test ./internal/shell '^TestTaskSession'
```

## 首次三机实测记录

在合入 Windows 分支 `0f64e8f` 并应用修复 `f9c70ab` 后，以 DeepSeek V4 Flash 运行合成采购合同场景。以下是最终一轮三个原生测试进程的结果。后续复跑时应以当轮三个日志为准。

| 检查点 | 观察结果 | 截图或日志 |
| --- | --- | --- |
| 会话范围 | 托管者可见项目任务卡，读取受限会话被拒绝，任务卡未暴露负责人 | `observer.log` |
| 跨机交接 | Windows 收到交接说明，放入草稿没有触发执行。首次指令由 Mac 执行，只共享步骤 | `controller-handoff.png`、`controller-steps.png` |
| 继续执行和版本 | 归还控制后再次获得授权。追问未重复天数，模型仍返回 15 日。v2 关联到第二次指令，Windows 显示 30 日和 15 日两行差异 | `controller-diff.png` |
| 停止与重连 | Windows 发起停止，Mac 确认中止并收回控制。旧指令被拒绝，恢复客户端连接后没有新增轮次 | `runner.log`、`controller.log` |
| 只读和撤权 | 只读时能看已共享的预览，留言和指令都被拒绝。撤权后，打开中的会话仅显示权限提示 | `observer-read-only.png`、`observer-removed.png` |
| 到期 | 隔离服务器拒绝过期指令，Windows 保留负责人身份，控制回到 Mac。测试精确检查按钮文案，避免把说明文字里的“指挥 AI”当成按钮 | `controller-expired.png`、`runner-closed.png` |

Windows 原生 31 项会话测试及 2 项副本路由测试均通过。回复预览用例额外连续运行 20 次通过。macOS 全量测试、两端构建和针对会话的竞态检查通过。
