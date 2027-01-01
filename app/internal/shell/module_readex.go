package shell

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"agentlite/internal/readex"
)

func init() {
	registerBuiltinModuleInstaller(func(s *Shell) {
		s.RegisterModule(s.readexModuleWithShell())
	})
}

func (s *Shell) openModuleBoardPage(moduleID, pageID string) {
	if s == nil {
		return
	}
	s.ensureConsoleState()
	ia := iaExt(s)
	if !ia.navRestoring && s.console.view != "" {
		if s.console.view != cViewModulePage || s.console.activeModuleID != moduleID || s.console.activeModulePageID != pageID {
			s.pushConsoleNavFrame(s.currentConsoleNavFrame())
		}
	}
	s.console.activeModuleID = moduleID
	s.console.activeModulePageID = pageID
	s.console.open = true
	wasRestoring := ia.navRestoring
	ia.navRestoring = true
	s.consoleSwitchView(cViewModulePage)
	ia.navRestoring = wasRestoring
	if moduleID == loopsModuleID {
		s.reloadLoopsDataOnUI()
	}
}

func (s *Shell) readexModuleWithShell() AgentLiteModule {
	return AgentLiteModule{
		ID:            readexModuleID,
		Name:          "Intelligent UI",
		Version:       "1.0.0",
		Author:        "Agent Lite Official",
		Seed:          "#2D6CDF",
		Description:   "120Hz 纯 Go 原生交互图解（Intelligent UI）与 Readex 双栏沉浸精读空间：支持对话流式内联 ```readex 参数滑块、2D 几何光路/连杆矢量画布（<Diagram>）、可拖拽旋转的 3D 参数曲面流形（<Scene3D>）、函数曲线（<Plot>）、[view_state] 参数快照自动回环、原生数学公式排版（$...$ / $$...$$）、文中 lab:// 参数链接，以及零滚动打断、可停靠段落旁/底部/自由悬浮的 AI 追问卡。",
		Enabled:       true,
		SkillName:     readexModuleID,
		SkillMarkdown: readexBuiltinSkillMarkdown,
		Actions: []ModuleActionSpec{
			{Name: "list", Description: "列出所有 Intelligent UI 精读工作空间", ReadOnly: true},
			{Name: "get", Description: "读取指定 Intelligent UI 精读空间的正文与全部 <Lab> 实验台源码", ReadOnly: true, ParamsHint: `{"workspace_id":"..."}`},
			{Name: "open", Description: "在主面板打开指定的 Intelligent UI 精读空间", ParamsHint: `{"workspace_id":"..."}`},
			{Name: "create", Description: "创建带精读正文与交互实验台的 Intelligent UI 空间并打开", ParamsHint: `{"title":"...","doc_markdown":"...","lab_title":"...","lab_source":"<Lab>...</Lab>"}`},
			{Name: "update", Description: "原地更新已有 Intelligent UI 精读空间的标题、精读正文或 <Lab> 交互实验台（实时热刷新界面）", ParamsHint: `{"workspace_id":"...","title":"...","doc_markdown":"...","lab_id":"...","lab_title":"...","lab_source":"<Lab>...</Lab>"}`},
			{Name: "delete", Description: "删除指定的 Intelligent UI 精读空间", ParamsHint: `{"workspace_id":"..."}`},
		},
		Pages: []ModulePageSpec{
			{
				ID:             readexPageID,
				Title:          "Intelligent UI",
				Subtitle:       "Readex · 120Hz 参数仿真 · 2D/3D 流形 · 原生数学公式 · 三态追问卡",
				Board:          true,
				FullBleed:      true,
				SurfaceEnabled: true,
				SurfaceWidth:   1180,
				SurfaceHeight:  780,
				RenderPage:     func(sh *Shell) { sh.renderReadexBoardPage() },
			},
		},
		HandleAction: func(ctx context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
			return s.handleReadexModuleAction(ctx, action, payload)
		},
	}
}

func (s *Shell) handleReadexModuleAction(_ context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
	if !s.isReadexEnabled() {
		return ModuleActionResult{}, errors.New("readex module is disabled")
	}
	svc := s.ReadexService()
	if svc == nil {
		return ModuleActionResult{}, errors.New("readex storage failed to initialize")
	}
	strArg := func(k string) string {
		v, _ := payload[k].(string)
		return strings.TrimSpace(v)
	}

	switch strings.ToLower(strings.TrimSpace(action)) {
	case "list", "status":
		list, err := svc.ListWorkspaces()
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("共有 %d 个 Readex 精读空间", len(list)),
			Data:    map[string]any{"workspaces": list},
		}, nil

	case "get", "read":
		wsID := strArg("workspace_id")
		if wsID == "" {
			wsID = s.readexState().activeWorkspaceID
		}
		ws, err := svc.GetWorkspace(wsID)
		if err != nil {
			return ModuleActionResult{}, err
		}
		labs, _ := svc.ListLabTabs(ws.ID)
		return ModuleActionResult{
			OK:      true,
			Message: ws.Title,
			Data:    map[string]any{"workspace": ws, "labs": labs},
		}, nil

	case "open":
		wsID := strArg("workspace_id")
		if wsID == "" {
			wsID = s.readexState().activeWorkspaceID
		}
		if wsID == "" {
			if list, err := svc.ListWorkspaces(); err == nil && len(list) > 0 {
				wsID = list[0].ID
			}
		}
		var openedWS any
		if wsID != "" {
			ws, err := svc.GetWorkspace(wsID)
			if err != nil {
				return ModuleActionResult{}, err
			}
			openedWS = ws
		}
		s.onMain(func() {
			st := s.readexState()
			if wsID != "" {
				st.activeWorkspaceID = wsID
				st.boardDetailOpen = true
				st.boardGalleryForced = false
				st.bumpWorkspaceRev()
			}
			s.openModuleBoardPage(readexModuleID, readexPageID)
		})
		data := map[string]any{"workspace_id": wsID}
		if openedWS != nil {
			data["workspace"] = openedWS
		}
		return ModuleActionResult{OK: true, Message: "opened readex workspace", Data: data}, nil

	case "create":
		title := strArg("title")
		if title == "" {
			title = "Readex 精读笔记"
		}
		doc := strArg("doc_markdown")
		if doc == "" {
			doc = "# " + title
		}
		baseSID := strArg("base_session_id")
		if baseSID == "" {
			baseSID = s.activeSessID()
		}
		ws, err := svc.CreateWorkspace(readex.Workspace{
			Title:         title,
			DocTitle:      title,
			DocMarkdown:   doc,
			BaseSessionID: baseSID,
			LayoutMode:    readex.LayoutSplit,
		})
		if err != nil {
			return ModuleActionResult{}, err
		}
		labSrc := strArg("lab_source")
		if labSrc != "" {
			labTitle := strArg("lab_title")
			if labTitle == "" {
				labTitle = title
			}
			if tb, lerr := svc.UpsertLabTab(readex.LabTab{
				WorkspaceID: ws.ID,
				Title:       labTitle,
				Source:      labSrc,
			}); lerr == nil {
				ws, _ = svc.SetWorkspaceLayout(ws.ID, readex.LayoutSplit, tb.ID)
			}
		}
		s.onMain(func() {
			st := s.readexState()
			st.activeWorkspaceID = ws.ID
			st.boardDetailOpen = true
			st.boardGalleryForced = false
			st.bumpWorkspaceRev()
			s.openModuleBoardPage(readexModuleID, readexPageID)
		})
		return ModuleActionResult{OK: true, Message: ws.ID, Data: map[string]any{"workspace": ws}}, nil

	case "update":
		wsID := strArg("workspace_id")
		if wsID == "" {
			wsID = s.readexState().activeWorkspaceID
		}
		ws, err := svc.GetWorkspace(wsID)
		if err != nil {
			return ModuleActionResult{}, err
		}
		nextTitle := strArg("title")
		if nextTitle != "" && nextTitle != ws.Title {
			ws, _ = svc.UpdateWorkspaceTitle(ws.ID, nextTitle)
		}
		nextDocTitle := strArg("doc_title")
		if nextDocTitle == "" {
			if nextTitle != "" {
				nextDocTitle = nextTitle
			} else {
				nextDocTitle = ws.DocTitle
			}
		}
		if docRaw, hasDoc := payload["doc_markdown"].(string); hasDoc && strings.TrimSpace(docRaw) != "" {
			ws, err = svc.UpdateWorkspaceDoc(ws.ID, nextDocTitle, docRaw, ws.DocArtifactID, ws.DocRevisionID)
			if err != nil {
				return ModuleActionResult{}, err
			}
		}
		if ws.BaseSessionID == "" && s.activeSessID() != "" {
			ws, _ = svc.SetWorkspaceBaseSession(ws.ID, s.activeSessID(), "")
		}
		labSrc := strArg("lab_source")
		if labSrc != "" {
			labID := strArg("lab_id")
			addNewLab, _ := payload["add_lab"].(bool)
			existingTabs, _ := svc.ListLabTabs(ws.ID)
			if labID == "" && !addNewLab {
				if ws.ActiveLabID != "" {
					labID = ws.ActiveLabID
				} else if len(existingTabs) > 0 {
					labID = existingTabs[0].ID
				}
			}
			labTitle := strArg("lab_title")
			ord := len(existingTabs) + 1
			liveVals := "{}"
			for _, et := range existingTabs {
				if et.ID == labID {
					ord = et.Order
					liveVals = et.LiveValuesJSON
					if labTitle == "" {
						labTitle = et.Title
					}
					break
				}
			}
			if labTitle == "" {
				labTitle = ws.Title
			}
			tb, lerr := svc.UpsertLabTab(readex.LabTab{
				ID:             labID,
				WorkspaceID:    ws.ID,
				Title:          labTitle,
				Source:         labSrc,
				LiveValuesJSON: liveVals,
				Order:          ord,
			})
			if lerr != nil {
				return ModuleActionResult{}, lerr
			}
			ws, _ = svc.SetWorkspaceLayout(ws.ID, ws.LayoutMode, tb.ID)
		}
		labs, _ := svc.ListLabTabs(ws.ID)
		s.onMain(func() {
			st := s.readexState()
			st.bumpWorkspaceRev()
			s.invalidate()
		})
		return ModuleActionResult{
			OK:      true,
			Message: "updated readex workspace " + ws.Title,
			Data:    map[string]any{"workspace": ws, "labs": labs},
		}, nil

	case "delete":
		wsID := strArg("workspace_id")
		if err := svc.DeleteWorkspace(wsID); err != nil {
			return ModuleActionResult{}, err
		}
		s.onMain(func() {
			st := s.readexState()
			if st.activeWorkspaceID == wsID {
				st.activeWorkspaceID = ""
				st.boardDetailOpen = false
			}
			st.bumpWorkspaceRev()
			s.invalidate()
		})
		return ModuleActionResult{OK: true, Message: "deleted readex workspace"}, nil

	default:
		return ModuleActionResult{}, fmt.Errorf("unknown readex action %q", action)
	}
}

func (s *Shell) seedShowcaseReadexWorkspace(svc *readex.Service) (readex.Workspace, error) {
	ws, err := svc.CreateWorkspace(readex.Workspace{
		Title:       "11 | 菲涅尔流形、生态瓶折射与 AgX 色管推导",
		DocTitle:    "11 | 扭转光线后，折射与色管推导 · 精读",
		DocMarkdown: showcaseReadexDocMarkdown,
		LayoutMode:  readex.LayoutSplit,
	})
	if err != nil {
		return readex.Workspace{}, err
	}
	tab1, err := svc.UpsertLabTab(readex.LabTab{
		WorkspaceID: ws.ID,
		Title:       "一、菲涅尔流形与生态瓶折射",
		Source:      showcaseFresnelLabSource,
		Order:       1,
	})
	_, _ = svc.UpsertLabTab(readex.LabTab{
		WorkspaceID: ws.ID,
		Title:       "二、双摆物理空间与环面构型流形",
		Source:      showcasePendulumTorusLabSource,
		Order:       2,
	})
	if err == nil {
		ws, _ = svc.SetWorkspaceLayout(ws.ID, readex.LayoutSplit, tab1.ID)
	}
	return ws, nil
}

const showcaseFresnelLabSource = `<Lab id="fresnel-terrarium" title="一、菲涅尔流形与生态瓶折射">
  <Row>
    <Diagram title="光线截面空间 E（入射 · 反射 · 折射）" xrange="-1.18,1.18" yrange="-1.05,1.05" height="220">
      <Rect x="-1.18" y="-1.05" w="2.36" h="1.05" tone="accent-soft" label="玻璃壁 n₂" />
      <Line x1="-1.15" y1="0" x2="1.15" y2="0" muted />
      <Line x1="0" y1="-0.98" x2="0" y2="0.98" dashed muted />
      <Arrow x1="-sin(rad)" y1="cos(rad)" x2="0" y2="0" tone="primary" label="入射 θ_i={theta}°" />
      <Arrow x1="0" y1="0" x2="sin(rad)" y2="cos(rad)" tone="ok" label="反射" />
      <Arrow x1="0" y1="0" x2="sin(radT)" y2="-cos(radT)" tone="warn" label="折射" />
      <Circle cx="0" cy="0" r="0.035" tone="warn" />
    </Diagram>
    <Scene3D title="构型曲面流形 Q（生态瓶穹顶 · 按住拖动旋转）" azimuth="34" elevation="24" height="220">
      <Mesh3D u="0,2*pi" v="0,pi/2" usteps="24" vsteps="14" x="cos(u)*sin(v)" y="sin(u)*sin(v)" z="cos(v)" wireframe="true" tone="primary" />
      <Curve3D t="0,2*pi" steps="72" x="cos(t)*sin(rad)" y="sin(t)*sin(rad)" z="cos(rad)" tone="ok" />
      <Point3D x="sin(rad)" y="0" z="cos(rad)" tone="warn" label="P(n)" />
      <Arrow3D x1="sin(rad)" y1="0" z1="cos(rad)" x2="1.28*sin(rad)" y2="0" z2="1.28*cos(rad)" tone="warn" />
    </Scene3D>
  </Row>

  <Slider name="theta" label="极角 θ_i" min="0" max="89" step="1" value="67" unit="°" />
  <Slider name="n" label="折射率 n" min="1.05" max="2.40" step="0.01" value="1.52" />

  <Row>
    <Preset label="掠射瓶缘 80°" set="theta=80, n=1.52" />
    <Preset label="正视瓶心 14°" set="theta=14, n=1.52" />
    <Preset label="生态瓶玻璃 (1.52)" set="n=1.52" />
    <Preset label="钻石晶体 (2.40)" set="n=2.40" />
    <Preset label="复位" reset />
  </Row>

  <Let name="rad" value="theta * pi / 180" />
  <Let name="sinT" value="sin(rad) / n" />
  <Let name="thetaT" value="asin(clamp(sinT, -1, 1)) * 180 / pi" />
  <Let name="radT" value="thetaT * pi / 180" />
  <Let name="rs" value="((cos(rad) - n*cos(radT)) / (cos(rad) + n*cos(radT)))^2" />
  <Let name="rp" value="((n*cos(rad) - cos(radT)) / (n*cos(rad) + cos(radT)))^2" />
  <Let name="R" value="0.5 * (rs + rp)" />

  <Row>
    <Value label="点 P 菲涅尔反射率 R(θ_i)" value="R * 100" unit="%" digits="2" tone="primary" />
    <Value label="斯涅尔折射角 θ_t" value="thetaT" unit="°" digits="1" tone="ok" />
    <Value label="透射占比 T" value="(1 - R) * 100" unit="%" digits="1" tone="ok" />
  </Row>

  <Callout when="theta >= 75" anchor="二、蒙特卡洛路径积分收敛界与 AgX 对数色管" tone="warn">已进入掠射区，反射率急剧攀升：右侧第二节解释为什么此时需要 AgX 色管。</Callout>
</Lab>`

const showcasePendulumTorusLabSource = `<Lab id="double-pendulum-torus" title="二、物理空间双摆 E 与抽象构型环面 Q">
  <Let name="a" value="alpha * pi / 180" />
  <Let name="b" value="beta * pi / 180" />
  <Let name="ax" value="0.52 * sin(a)" />
  <Let name="ay" value="-0.52 * cos(a)" />
  <Let name="bx" value="ax + 0.44 * sin(b)" />
  <Let name="by" value="ay - 0.44 * cos(b)" />

  <Row>
    <Diagram title="物理空间 E（双摆质点 A、B）" xrange="-1.15,1.15" yrange="-1.15,0.65" height="220">
      <Line x1="0" y1="0" x2="0" y2="-0.95" dashed muted />
      <Line x1="0" y1="0" x2="ax" y2="ay" tone="primary" width="3" />
      <Line x1="ax" y1="ay" x2="bx" y2="by" tone="ok" width="3" />
      <Circle cx="0" cy="0" r="0.04" tone="muted" label="O" />
      <Circle cx="ax" cy="ay" r="0.055" tone="primary" label="A" />
      <Circle cx="bx" cy="by" r="0.055" tone="ok" label="B" />
    </Diagram>
    <Scene3D title="构型空间 Q = S¹ × S¹（环面流形 · 拖动旋转）" azimuth="38" elevation="28" height="220">
      <Mesh3D u="0,2*pi" v="0,2*pi" usteps="26" vsteps="16" x="(1.0 + 0.42*cos(v))*cos(u)" y="(1.0 + 0.42*cos(v))*sin(u)" z="0.42*sin(v)" wireframe="false" tone="primary" />
      <Curve3D t="0,2*pi" steps="64" x="(1.0 + 0.42*cos(t))*cos(a)" y="(1.0 + 0.42*cos(t))*sin(a)" z="0.42*sin(t)" tone="ok" />
      <Point3D x="(1.0 + 0.42*cos(b))*cos(a)" y="(1.0 + 0.42*cos(b))*sin(a)" z="0.42*sin(b)" tone="warn" label="q=(α,β)" />
    </Scene3D>
  </Row>

  <Slider name="alpha" label="上杆角 α" min="-180" max="180" step="1" value="67" unit="°" />
  <Slider name="beta" label="下杆角 β" min="-180" max="180" step="1" value="0" unit="°" />

  <Row>
    <Preset label="只转上杆 (90°, 0°)" set="alpha=90, beta=0" />
    <Preset label="折叠反相 (60°, -120°)" set="alpha=60, beta=-120" />
    <Preset label="复位平衡态" reset />
  </Row>
</Lab>`

const defaultOscillatorLabSource = `<Lab id="damped-osc" title="阻尼谐振子响应">
  <Slider name="g" label="阻尼 γ" min="0" max="1.5" step="0.05" value="0.25" />
  <Slider name="w" label="频率 ω" min="1" max="10" step="0.2" value="4.0" unit="rad/s" />
  <Plot title="位移 x(t) 与指数衰减包络" x="t" from="0" to="10">
    <Curve y="exp(-g*t)*cos(w*t)" label="x(t)" tone="primary" />
    <Curve y="exp(-g*t)" label="包络" dashed tone="muted" />
  </Plot>
  <Value label="固有周期 T" value="2*pi/w" unit="s" digits="2" />
</Lab>`

const showcaseReadexDocMarkdown = `# 11 | 菲涅尔流形、生态瓶折射与 AgX 色管推导

在左侧实验台中拖动 **极角 $\theta_i$** 与 **折射率 $n$**（或切到第二页观察双摆的环面构型空间 $Q = S^1 \times S^1$），同时对照下方推导。**划选任意文字**或**点击任一独立公式**，回车即可在原处得到解释。文中的参数链接会直接拨动实验台，先试试 [正视瓶心 14°](lab://set?theta=14&n=1.52) 与 [掠射瓶缘 80°](lab://set?theta=80&n=1.52)。

## 一、从单点内积推广到流形上的黎曼度量场

对于光滑流形 $M$ 上的每一点 $p \in M$，我们在切空间 $T_p M$ 上赋予一个平滑变化的正定对称双线性内积：

$$g_p : T_p M \times T_p M \longrightarrow \mathbb{R}$$

注意这里的下标 $p$ 至关重要：不同点处的切空间 $T_p M$ 与 $T_q M$ 本身是不同的向量空间。当我们对双曲旋转曲面扭转经线（引入剪切系数 $k$）后，局部坐标 $(s, \phi)$ 下的第一基本形式度量矩阵与面积元变为：

$$G = \frac{1}{\cosh^2 s} \begin{pmatrix} 1 + k^2 & k \\ k & 1 \end{pmatrix}, \qquad dA = \sqrt{\det G} \, ds \, d\phi$$

对应的动能二次型中便自然长出了交叉项：

$$K = \frac{m}{2 \cosh^2 s} \left[ \dot{s}^2 + (\dot{\phi} + k \dot{s})^2 \right]$$

当 $\dot{\phi} = -k \dot{s}$ 时交叉括号归零，真实方位角保持恒定；面积只看行列式（该剪切矩阵的行列式恒为 $1$），而正交性看非对角元，夹角余弦为 $k / \sqrt{1 + k^2} \neq 0$。

---

## 二、蒙特卡洛路径积分收敛界与 AgX 对数色管

在有限采样数 $n$ 下，光线追踪蒙特卡洛路径积分算子 $A_n$ 逼近真实辐射度传输算子 $A$ 的 $L_2$ 范数误差满足：

$$\| (A - A_n) f \|_2 \le \frac{1}{2\sqrt{n}} \| f \|_2 \longrightarrow 0$$

当窗光以掠射角（例如 [入射角 80°](lab://set?theta=80&n=1.52)，对比 [钻石折射率 2.40](lab://set?theta=80&n=2.4)）入射生态瓶弯曲玻璃壁（$n = 1.52$）时，斯涅尔定律给出折射角 $\sin\theta_t = \frac{1}{n}\sin\theta_i$，而非偏振光的菲涅尔反射率 $R(\theta_i) = \frac{1}{2}(R_s + R_p)$ 急剧攀升至高光区。最终送往屏幕的辐射亮度映射必须经过色管压缩：

$$L_{\mathrm{display}} = \mathrm{AgX\_LogMap}\left( \int_\Omega f_r(\omega_i, \omega_o) L_i \cos\theta_i \, d\omega_i \right)$$

**为什么必须开 AgX 色管？** 传统标准 sRGB 在线性辐射亮度 $L > 1.0$ 时会直接硬截断为 $(255, 255, 255)$ 的死白塑料块；而 **AgX** 先在对数域平滑压缩高动态菲涅尔镜面高光并沿色度轨迹自然去饱和，才能让玻璃掠射高光与瓶底青苔漫反射暗部同时保留胶片层次。`

const readexBuiltinSkillMarkdown = `---
name: readex
description: 120Hz 原生流式交互图解（Intelligent UI ` + "```readex" + ` 块）与双栏沉浸精读实验室（Readex）。用于用可拖动参数滑块、2D 几何光路/连杆图、3D 可旋转曲面流形、函数曲线及双栏精读+悬浮追问卡解释数学物理公式、工程权衡、金融计算与论文推导。
---

# Readex + Intelligent UI 使用指南

## 1. 三大支柱边界
- **交付正式文档 / 表格 / PPT / 设计画板** -> 走 ` + "`strict_office` / `artifact_studio` / `artifact_manage`" + `。
- **构建需要长期保存用户录入业务数据的 CRUD 微应用** -> 走 ` + "`artifact_builder`" + `（React 18 TSX + SQLite）。
- **讲解原理、公式推导、参数敏感度对比、几何/物理仿真、房贷/成本测算或论文精读** -> 直接在回复正文中内嵌 **` + "```readex" + `** 交互块（或调用 ` + "`module_control(module_id:\"readex\", action:\"create\", ...)`" + ` 打开双栏精读实验室）。

## 2. 内联 ` + "```readex" + ` 语法规范
无需工具调用、无需写 HTML/CSS。直接在 Markdown 段落间输出 ` + "```readex" + ` 代码块，边流式输出即可边拖动交互：

- **控件与预设**：
  - ` + "`<Slider name=\"theta\" label=\"极角 θ_i\" min=\"0\" max=\"89\" step=\"1\" value=\"67\" unit=\"°\" />`" + `
  - ` + "`<Choice name=\"mode\" label=\"色管\" options=\"sRGB,AgX\" value=\"AgX\" />`" + `、` + "`<Toggle name=\"env\" label=\"显示包络\" value=\"true\" />`" + `
  - ` + "`<Preset label=\"掠射 80°\" set=\"theta=80, n=1.52\" />`" + `、` + "`<Preset label=\"复位\" reset />`" + `
- **变量与读数**：
  - ` + "`<Let name=\"rad\" value=\"theta * pi / 180\" />`" + `（支持三角/双曲函数、` + "`clamp`" + `、` + "`sum(k,1,n,expr)`" + `、三元表达式；复杂迭代可用 ` + "`<Script>...</Script>`" + `）
  - ` + "`<Value label=\"反射率 R\" value=\"R * 100\" unit=\"%\" digits=\"2\" tone=\"primary|ok|warn|danger\" />`" + `
- **三类 120Hz 原生 GPU 图形画布**（可放进 ` + "`<Row>...</Row>`" + ` 并排）：
  1. ` + "`<Plot title=\"...\" x=\"t\" from=\"0\" to=\"10\"><Curve y=\"exp(-g*t)*cos(w*t)\" label=\"x(t)\" /><Curve y=\"exp(-g*t)\" dashed tone=\"muted\" /></Plot>`" + `
  2. ` + "`<Diagram title=\"...\" xrange=\"-1.2,1.2\" yrange=\"-1.1,1.1\"><Rect .../><Line .../><Arrow x1=\"...\" y1=\"...\" x2=\"0\" y2=\"0\" label=\"入射\" tone=\"primary\"/><Circle .../><Arc .../></Diagram>`" + `
  3. ` + "`<Scene3D title=\"...\" azimuth=\"34\" elevation=\"24\"><Mesh3D u=\"0,2*pi\" v=\"0,pi/2\" x=\"cos(u)*sin(v)\" y=\"sin(u)*sin(v)\" z=\"cos(v)\" wireframe=\"true\"/><Curve3D .../><Point3D .../><Arrow3D .../></Scene3D>`" + `

- **条件提示**（满足条件时出现，点击跳到正文对应标题）：
  - ` + "`<Callout when=\"theta >= 75\" anchor=\"二、掠射与色管\" tone=\"warn\">已进入掠射区</Callout>`" + `（` + "`when`" + ` 为表达式；` + "`anchor`" + ` 写精读正文里的标题文字）

当用户调整过滑块参数后继续提问时，系统会自动在消息前附带 ` + "`[view_state]...[/view_state]`" + ` 快照，请直接读取用户最新参数值作答，无需让用户重复输入参数。

## 3. 双栏精读空间创建与原地迭代（` + "`module:readex`" + `）
- 创建新精读空间：调用 ` + "`tool_search(\"module_control\")`" + ` 后执行 ` + "`module_control(action:\"call\", module_id:\"readex\", module_action:\"create\", params:{\"title\":\"...\",\"doc_markdown\":\"...\",\"lab_title\":\"...\",\"lab_source\":\"<Lab>...</Lab>\"})`" + `。
- 迭代更新已有精读空间：先按需用 ` + "`module_action:\"get\"`" + ` 读取现有 ` + "`workspace_id`" + ` 的正文与 ` + "`labs`" + `，再调用 ` + "`module_control(action:\"call\", module_id:\"readex\", module_action:\"update\", params:{\"workspace_id\":\"...\",\"title\":\"...\",\"doc_markdown\":\"...\",\"lab_id\":\"...\",\"lab_title\":\"...\",\"lab_source\":\"<Lab>...</Lab>\"})`" + `（若想新增第二个实验标签页而非覆盖当前页，设 ` + "`\"add_lab\":true`" + `），界面会实时热刷新。
- 用户在精读页底部切到「✦ 改写」、或在追问卡上点「✦ 并入本篇」时，界面已先保存可撤销的版本；只需原地 ` + "`update`" + `，不要新建空间。

## 4. 正文与实验台联动
- 正文里用普通 Markdown 链接拨动实验台参数：` + "`[掠射 80°](lab://set?theta=80&n=1.52)`" + `，参数名与 ` + "`<Slider>` / `<Choice>` / `<Toggle>`" + ` 的 ` + "`name`" + ` 一致，数值须在控件的 min/max 之内。用户点击后可一键还原。
- 其他写法：` + "`lab://preset/<预设名>`" + ` 应用预设；` + "`lab://tab/<标签页标题>`" + ` 切换实验标签页；` + "`lab://<Lab id>/set?...`" + ` 指定某个实验台。
- 每个关键结论配一条 ` + "`lab://set?...`" + ` 链接，并在 ` + "`<Lab>`" + ` 里用 ` + "`<Callout when=\"...\" anchor=\"...\">`" + ` 指回对应小节，形成双向跳转。
- 正文第一行若重复空间标题（` + "`# 标题`" + `），界面会自动隐藏，不必刻意去掉。
`
