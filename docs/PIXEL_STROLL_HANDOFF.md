# 微风小镇（`pixel-stroll`）模块交接文档（Handoff）

> 更新日期：2026-12-15  
> 当前分支：`feat/md3e-bright`（最新本地提交 `4fae44f`，较 `origin/main` 领先 6 个本地提交，**尚未 push，尚未发版 v0.8.12**）  
> 本机构建：已通过 `./scripts/build-macos.sh --install` 原地签名并安装至 `/Applications/Agent Lite.app`

---

## 1. 模块定位与当前状态

「微风小镇」（Module ID: `pixel-stroll`，Page ID: `town`，Surface: `module:pixel-stroll/town`）是 Agent Lite 的内置独立插件模块（与「金鱼池塘」同级），定位为**零数值、可随时逛街发呆与同事局域网联机互动的桌面像素小镇**。

当前版本（v4.0 Kynseed 美术重制）已完成从「程序化体素 + 2× 放大」到 **星露谷鹈鹕镇+农场地图 × Kynseed 2D 手绘感像素精灵** 的全面升级：

| 指标 | 当前实测值 | 备注 |
| --- | --- | --- |
| 逻辑画布 / 世界尺寸 | `960×540` / `2400×1240` | 1 艺术像素 = 1 帧缓冲像素，不改世界坐标与碰撞 |
| 渲染性能（非 race） | **2.42 ms/帧**（~413 FPS 裕度） | 4 协程并行地面/水体/光图，原体素版为 6.50 ms/帧 |
| 嵌入精灵数量 / 体积 | **149 张**调色板 PNG / **668 KB** | 82 色统一 Kynseed OKLab 主调色板 |
| 主二进制净增量 | **+98 KB**（37.68 MB → 37.77 MB） | 删去 ~3900 行体素代码基本抵消素材体积 |
| 自动化测试 | `go test -race -run TestPixelStroll` & `go test ./...` 全绿 | 含精灵图集完整性、无竖条纹、昼夜、水陆、钓鱼、联机测试 |

---

## 2. 架构总览与文件地图

```mermaid
flowchart LR
    Refs["5 张 Kynseed 参考图"] -->|"psart palette (OKLab k-means)"| Pal["internal/pixelart\n82 色主调色板"]
    Raw["scratch/psart_raw/*.jpg\n(仅存本地 scratch, 不入库)"] -->|"psart process\n抠图→量化→表决缩小→去孤点→描边"| Assets["internal/shell/assets/pixelstroll/\n149 PNG + index.json + manifest.json"]
    Pal --> Assets
    Assets -->|"go:embed + sync.Once"| Sprites["pixel_stroll_sprites.go\n2D 精灵与深度渲染器"]
    Pal --> Terrain["pixel_stroll_terrain.go\nKynseed 地面烘焙与装饰散布"]
    Sprites --> Engine["pixel_stroll_engine.go\n昼夜/风场/草海/实体模拟/主渲染"]
    Terrain --> Engine
    Net["pixel_stroll_net.go\n局域网房主/加入 + 漂流瓶"] --> Module["module_pixel_stroll.go\nMyGo UI / Action / 存档 / AI 镇民"]
    Engine --> Module
```

### 核心文件清单

| 路径 | 行数 | 职责 |
| --- | --- | --- |
| `app/internal/pixelart/palette.go` | 137 | 82 色主调色板（索引 0 透明 + 48 个命名角色色 + 合并生成色） |
| `app/internal/pixelart/palette_gen.go` | 42 | `psart palette` 生成的 33 个 OKLab k-means 补充色 |
| `app/internal/pixelart/oklab.go` | 140 | sRGB↔OKLab 转换、距离计算、带缓存的 `Nearest(c)` / `NearestOKLab` |
| `app/internal/pixelart/sprite.go` | 95 | 调色板 PNG 编码（BestCompression）与 RGBA 解码 |
| `app/tools/psart/main.go` | 26 | 离线素材 CLI 入口（`palette` / `process`） |
| `app/tools/psart/palette.go` | 284 | 参考图采样（20 万像素）+ OKLab k-means++ 聚类 + 色卡导出 |
| `app/tools/psart/process.go` | 934 | 边框中位色 Flood-fill 抠图、连通块按行聚类、统一缩放、多数表决降采样、去孤点、色偏描边、帧底部对齐、3× `contact.png` |
| `app/internal/shell/assets/pixelstroll/` | 151 文件 | `manifest.json`、`index.json`、149 张调色板 PNG（共 668 KB） |
| `app/internal/shell/pixel_stroll_sprites.go` | 422 | `go:embed` 图集加载、程序化栅栏/桥栏精灵、`renderSprite` / `renderCharacterSprite` / `renderAnimalSprite` |
| `app/internal/shell/pixel_stroll_terrain.go` | 735 | Kynseed 地面纹理（叶簇草地、Voronoi 石板、卵石土路、带钉木板、薄荷水体、圆石崖壁）、边缘羽化、落樱点、`scatterDecor` |
| `app/internal/shell/pixel_stroll_engine.go` | 3755 | 世界几何与碰撞 mask、20 分钟昼夜光影、风场与稀疏草海、NPC/动物/种植/翻垃圾/钓鱼模拟、主 `render()` |
| `app/internal/shell/pixel_stroll_animals.go` | 40 | 10 种 Q 版农场动物目录 `psAnimalCatalog` 与互动台词 |
| `app/internal/shell/pixel_stroll_net.go` | 1021 | 局域网 Host/Join HTTP 房间服务（默认 `:19826`）、状态同步、漂流瓶、A2A 轻量广播 |
| `app/internal/shell/module_pixel_stroll.go` | 1657 | 插件注册、11 个 Action 处理、MyGo UI（MD3 Expressive Bright）、点击/WASD 交互、AI 镇民调用、`stroll.json` 持久化 |
| `app/internal/shell/module_pixel_stroll_test.go` | 753 | 精灵完整性测试、水陆分离与移动测试、性能基准、UI 卡片测试、联机测试、预览图导出器 |

> 注：旧体素构建文件 `pixel_stroll_buildings.go` 已删除，切勿恢复体素渲染路径。

---

## 3. 美术管线与新增/替换精灵 SOP

所有精灵均由 `manifest.json` 驱动，遵循「**原始图只放 scratch，处理后的调色板 PNG 入库**」原则。

### 3.1 关键命令（在 `app/` 目录执行）

```bash
# 1) 重新从参考图提取补充调色板（一般无需重跑）
go run ./tools/psart palette \
  -refs "<ref1>,<ref2>,..." -k 40 \
  -out internal/pixelart/palette_gen.go \
  -swatch /tmp/palette.png

# 2) 全量或增量处理原始精灵表
go run ./tools/psart process \
  -manifest internal/shell/assets/pixelstroll/manifest.json \
  -raw <raw_dir> \
  -out internal/shell/assets/pixelstroll \
  -debug <debug_dir>
# 迭代单张图可追加：-only "farmhouse.jpg,char_0.jpg"
```

### 3.2 `manifest.json` 字段速查

| 字段 | 作用 |
| --- | --- |
| `raw` / `names` | 原始文件名（支持 `.jpg`/`.png`/`.webp`）及按「行聚类→行内从左到右」切分后的输出名列表 |
| `scale` | 整张表统一缩放比例 `{"ref": 0, "width": N}` 或 `"height": N`（确保动画/三视图比例一致） |
| `groups` | 多组不同尺寸物体同表时（如 4×3 蔬菜作物表），每组独立统一缩放 `{"indices":[0,1,2],"ref":2,"height":24}` |
| `flipIndices` | 可选，对指定切分块做无损水平镜像（确保所有 `*_right*` 精灵真正面朝右） |
| `mergeGap` | 连通块膨胀合并半径（像素，常用 `6` 或 `8`）；若块数报错，查看 `<debug>/<stem>_err.png` 调 `mergeGap`/`minArea`/`rowTol` |
| `outline` | `true` 时对紧邻透明的边缘像素应用 OKLab 色偏加深描边（`L*0.55, a+0.01, b-0.02`，跳过原本 `L<0.30` 的暗像素） |
| `emissive` | `true` 时在引擎夜间渲染中保留暖亮像素（`R>220, G>160, B<150`）不压暗并提亮（用于 15 栋建筑和路灯） |
| `frames` | `true` 时将同表所有帧按**底部中心对齐**补齐至统一画布尺寸（用于 10 种动物与 6 套人物） |

### 3.3 精灵命名约定（引擎硬依赖）

- **建筑/固定道具/树/装饰**：直接按 `kind` 命名，如 `farmhouse`, `pierres`, `sakura_big`, `lamp`, `trash_closed`, `trash_open`, `sewer`, `barrel`, `lilypad`, `cattails` 等。
- **作物（7×3）**：`crop_<id>_<0|1|2>`（`parsnip`, `pumpkin`, `potato`, `cauliflower`, `tulip`, `sunflower`, `lavender`）。
- **动物（10×3）**：`animal_<kind>_<down|right|up>`（朝左由引擎镜像 `right`）。
- **人物（6×3×3）**：`char<0..5>_<down|right|up>_<0|1|2>`（`0`=站立，`1`=迈左脚，`2`=迈右脚；朝左由引擎镜像 `right`）。

### 3.4 生成原图的 Prompt 规范

- 纯品红 `#FF00FF` 平铺背景，明确禁止地面、投影、文字、边框、网格线。
- 3/4 俯视 RPG 视角（约 50° 俯角，左上光照），深紫红描边，禁用抗锯齿/模糊/渐变。
- 若多图合一（如 3×3 人物或 1×3 动物），要求宽品红间距且每个物体为单一连通轮廓。

---

## 4. 渲染引擎关键不变量与避坑指南

修改 `pixel_stroll_engine.go`、`pixel_stroll_sprites.go`、`pixel_stroll_terrain.go` 时务必守住以下铁律：

1. **共享物理深度缓冲公式（严禁加正偏置）**：
   - 地面：`d = wy * psCosE`
   - 草丝：`d = fwy * psCosE + float32(step) * psSinE`
   - 精灵（普通）：第 `row` 行离地高度 `h = float32(sp.h-1-row) + lift`，`d = footY * psCosE + h * psSinE`
   - 贴花（`decal: true`，如 `sewer`、`lilypad`、`flowerpatch`）：`d = float32(camY+sy) * psCosE + 0.3`
   - *原因*：偏置会导致草丝穿插人物/建筑或遮挡顺序错乱。
2. **整数像素对齐（防竖条纹闪烁）**：
   - 精灵锚点、摇摆每行偏移 `int(math.Round(swayPx * t * t))`、走路离散 4 帧循环 `[0, 1, 0, 2]` 全部取整。
   - `snapCardinalDir(facing)` 返回：`0=South(down)`, `1=East(right)`, `2=North(up)`, `3=West(right+mirror)`。
3. **碰撞与地形几何冻结**：
   - `buildWorld()` 中的区域布尔判断、`e.mask`（`Grass/Path/Water/Solid`）、`e.waterD`、`addProp` 坐标与 `solidRX/solidRY` 不要轻易改动。
   - `bakeTerrainBorders` 的路边不规则羽化**只改 `e.terrain` 颜色，绝不修改 `e.mask`**。
   - `scatterDecor` 写入独立切片 `e.decorProps`，**绝不添加碰撞**；且跳过农场池塘木栈桥区域（`x:198..276, y:794..858`）和桥面。
4. **昼夜与自发光**：
   - 20 分钟真实时间 = 镇上一整天（`psDayCycleSeconds = 1200.0`，`0.0=06:00`, `0.25=12:00`, `0.50=18:00`, `0.75=00:00`）。
   - 光照场 `e.lightMap` 启动时由 `bakeLightMap()` 预烘焙，运行时 O(1) 查表。
   - 天气自动在 `sunny` / `breeze` / `rain` 间平滑切换，风力已调柔（温和春风），切勿调大以免出现斜视错觉。

---

## 5. 玩法、Action、持久化与联机接口

### 5.1 零数值休闲玩法与 11 个注册 Action

在 `module_pixel_stroll.go` 注册了 11 个 Agent 可调用 Action（`TestPixelStrollModuleRegistrationActionsAndTamperGuard` 会校验数量为 `11`）：
- `status`：查看当前位置、时间、天气、作物、动物、联机与钓鱼状态
- `walk_to`：步行前往指定地标（农场、鸭子池塘、牧场、镇广场、皮埃尔、餐吧、铁匠铺、博物馆、喷泉等 14 个地标）
- `farm`：子操作 `plant` / `water` / `select_crop`（24 块耕地，7 种作物与花束，浇水加速生长）
- `place_animal`：在牧场（陆地动物）或鸭子池塘（小鸭子）放置 Q 版小动物，点击可撸出爱心和台词
- `rummage_trash`：翻 4 处镇上铁皮垃圾桶，触发趣味彩蛋与周围镇民反应
- `ai_npc`：开关 AI 镇民靠近自动发言（直接复用 Agent Lite 的 provider）
- `set_outfit`：切换 6 套服装（`psOutfitCount = 6`：草帽旅人、樱粉贝雷、暖阳咖啡师、森林游侠、星夜巫师、海港水手）
- `say`：头顶冒泡发言（联机时实时同步）
- `lan_room`：子操作 `host` / `join` / `leave`（零 Token 局域网开房与加入）
- `fishing`：子操作 `cast` / `start` / `reel` / `toss_bottle`（支持农场池塘栈桥与鹈鹕河岸主动下杆、咬钩感叹号提杆与漂流瓶）
- `dispatch_courier`：触发 A2A 送信橘猫穿过小镇

### 5.2 持久化与联机协议

- **持久化**：状态保存为 `stroll.json`（位于 Agent Lite 数据目录下），记录坐标、装扮、步数、AI 开关、24 块耕地状态、已放置动物、漂流瓶与渔获。
- **局域网联机**：房主起 HTTP 服务（默认 `:19826`，端口占用自动回退 `:0`），客户端按 ~6.6 Hz 轮询 `POST /stroll/sync`；单机模式零后台协程。

---

## 6. 验证、预览与构建发布 SOP

### 6.1 日常开发验证命令

```bash
cd /Users/lu/Documents/data/local/agent-lite/app

# 编译与静态检查
go build ./...
go vet ./internal/pixelart/ ./tools/psart/

# 竞争检测与全量测试
go test -race -run TestPixelStroll -v ./internal/shell/
go test ./...

# 非 race 性能确认（应 <= 9 ms/帧，当前 2.42 ms/帧）
go test -run TestPixelStrollEngineWaterMaskStrictSeparationAndMovement -v ./internal/shell/

# 导出 8 张全场景回归截图（晨间农场/动物池塘/正午广场/东岸钓鱼/双夜景/4x人物特写/联机送信猫）
PIXEL_STROLL_EXPORT_DIR=/tmp/pixel_stroll_preview go test -run TestPixelStroll ./internal/shell/
```

### 6.2 本机安装与发版红线

- **本机安装**：务必在仓库根目录运行 `./scripts/build-macos.sh --install`（使用固定 `Agent Lite Dev` 证书签名并通过 `ditto` 原地覆盖）。**严禁删除 `/Applications/Agent Lite.app`**，否则会导致 macOS TCC 屏幕录制/辅助功能授权失效。
- **Git 洁癖**：仓库根目录存在未跟踪用户文件 `docs/benchmark/`、`docs/bright-light-demo.html`、`docs/lawrence-2-prototype.html`、`docs/muse-mac-replica.html`，**切勿 `git add .` 提交或删除它们**；也切勿把原始生成图提交进仓库。
- **待发版 `v0.8.12` 清单**（等用户验收当前本机版本后执行）：
  1. 参考上一次发版提交 `9b51ef6`（`v0.8.11`）更新版本号至 `0.8.12`；
  2. 跑通 `go test ./...` 并提交版本更新；
  3. 同步合并 `feat/md3e-bright` 到 `main` 并 push；
  4. 运行 `./scripts/build-macos.sh --install` 生成签名 DMG；
  5. 打标签 `v0.8.12` 并用 `gh release create` 上传签名 `.dmg`。

---

## 7. 产品设计硬性约束与后续可迭代方向

### 必须遵守的约束
- **UI 风格**：所有模块卡片与悬浮控制栏严格遵守 **Material Design 3 Expressive Bright**，**严禁毛玻璃（`Blur()`）**。
- **零数值体验**：种地、浇水、撸动物、翻垃圾、钓鱼均不引入金币/体力/背包数值负担。
- **已移除的旧入口**：不要再加回「2.15× 切片展开」「视角切换」「镇广场公告栏 UI 面板」。

### 后续可选迭代建议（视用户反馈）
1. **发布 `v0.8.12`**：待用户实机体验 Kynseed 新画风后，打包发版供同事自动升级测试联机。
2. **季节/节日换肤**：复用现有 `psart` 调色板与 `pixel_stroll_terrain.go` 角色色，只需切换一组秋季/雪景调色板映射即可低成本实现四季主题。
3. **室内或微互动彩蛋**：例如点击路灯开关、点击长椅坐下、小动物之间互相打招呼、钓鱼水花与渔获小图标弹窗。
4. **文档注释小清理**：`module_pixel_stroll.go` 顶部注释（L25-L31）仍写着旧的 "2x surface-culled Sprite Stacking voxel / ~85k grass blades"，下次顺手改该文件时可一并更新为 2D Kynseed 精灵说明。
