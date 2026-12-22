#!/usr/bin/env python3
"""Generate an authentic, high-complexity Chinese OOXML .docx torture-test fixture
covering GB/T 9704 red-header styling, multi-level numbering, Track Changes (<w:ins>/<w:del>),
Word comments, cross-page repeating-header merged-cell tables, headers/footers with PAGE/NUMPAGES,
footnotes, callout borders/shading, and embedded PNG chart + red circular seal."""

import math
import os
import struct
import zipfile
import zlib

OUT_DIR = "/Users/lu/.gemini/antigravity/brain/c5cd9de3-bcb2-46f6-97a3-23abd6f76bc5/scratch/strict-word-bakeoff/public"
os.makedirs(OUT_DIR, exist_ok=True)
OUT_DOCX = os.path.join(OUT_DIR, "complex_torture_test.docx")


def encode_png_rgba(w: int, h: int, pixels: bytearray) -> bytes:
    def chunk(tag: bytes, data: bytes) -> bytes:
        crc = zlib.crc32(tag + data) & 0xFFFFFFFF
        return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", crc)

    raw = bytearray()
    stride = w * 4
    for y in range(h):
        raw.append(0)
        raw.extend(pixels[y * stride : (y + 1) * stride])
    ihdr = struct.pack(">IIBBBBB", w, h, 8, 6, 0, 0, 0)
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", ihdr)
        + chunk(b"IDAT", zlib.compress(bytes(raw), 6))
        + chunk(b"IEND", b"")
    )


def make_chart_png() -> bytes:
    """Create a crisp 640x240 RGBA bar chart PNG."""
    w, h = 640, 240
    px = bytearray(w * h * 4)

    def set_px(x, y, r, g, b, a=255):
        if 0 <= x < w and 0 <= y < h:
            i = (y * w + x) * 4
            px[i : i + 4] = bytes((r, g, b, a))

    def fill_rect(x0, y0, x1, y1, r, g, b, a=255):
        for y in range(max(0, y0), min(h, y1)):
            for x in range(max(0, x0), min(w, x1)):
                set_px(x, y, r, g, b, a)

    fill_rect(0, 0, w, h, 250, 251, 254, 255)
    # Outer crisp border
    fill_rect(0, 0, w, 2, 212, 220, 232)
    fill_rect(0, h - 2, w, h, 212, 220, 232)
    fill_rect(0, 0, 2, h, 212, 220, 232)
    fill_rect(w - 2, 0, w, h, 212, 220, 232)
    # Horizontal grid lines
    for gy in (44, 88, 132, 176, 208):
        fill_rect(48, gy, w - 32, gy + 1, 224, 230, 240)
    # Axis
    fill_rect(48, 36, 50, 209, 100, 116, 139)
    fill_rect(48, 208, w - 30, 210, 100, 116, 139)
    # Grouped bars (4 quarters x 2 series)
    groups = [(105, 140), (132, 168), (154, 185), (170, 198)]
    palette = [(30, 58, 95), (51, 92, 189), (45, 114, 120), (192, 0, 0)]
    for idx, (v1, v2) in enumerate(groups):
        gx = 86 + idx * 130
        c1 = (30, 58, 95)
        c2 = palette[idx % len(palette)]
        fill_rect(gx, 208 - v1, gx + 38, 208, *c1)
        fill_rect(gx + 46, 208 - v2, gx + 84, 208, *c2)
    return encode_png_rgba(w, h, px)


def make_red_seal_png() -> bytes:
    """Create a crisp 220x220 transparent red circular official seal PNG with 5-point star."""
    w, h = 220, 220
    px = bytearray(w * h * 4)
    cx, cy = w / 2.0, h / 2.0

    def in_star(x, y, r_outer=34.0, r_inner=13.5):
        pts = []
        for i in range(10):
            ang = -math.pi / 2 + i * math.pi / 5.0
            r = r_outer if i % 2 == 0 else r_inner
            pts.append((cx + r * math.cos(ang), cy + r * math.sin(ang)))
        inside = False
        j = len(pts) - 1
        for i in range(len(pts)):
            xi, yi = pts[i]
            xj, yj = pts[j]
            if ((yi > y) != (yj > y)) and (x < (xj - xi) * (y - yi) / (yj - yi + 1e-9) + xi):
                inside = not inside
            j = i
        return inside

    for y in range(h):
        for x in range(w):
            dist = math.hypot(x - cx, y - cy)
            # Outer thick ring, inner thin ring, tick marks & center star
            ang = math.atan2(y - cy, x - cx)
            ring_outer = 92 <= dist <= 102
            ring_inner = 83 <= dist <= 85.5
            arc_ticks = 64 <= dist <= 76 and abs(math.sin(ang * 14)) > 0.72 and y < cy + 48
            bottom_bar = 66 <= dist <= 74 and y > cy + 45 and abs(x - cx) < 55
            if ring_outer or ring_inner or arc_ticks or bottom_bar or in_star(x, y):
                i = (y * w + x) * 4
                px[i : i + 4] = bytes((200, 24, 24, 232))
    return encode_png_rgba(w, h, px)


CONTENT_TYPES_XML = """<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Default Extension="png" ContentType="image/png"/>
  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
  <Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/>
  <Override PartName="/word/numbering.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.numbering+xml"/>
  <Override PartName="/word/comments.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.comments+xml"/>
  <Override PartName="/word/footnotes.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.footnotes+xml"/>
  <Override PartName="/word/header1.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.header+xml"/>
  <Override PartName="/word/footer1.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.footer+xml"/>
  <Override PartName="/word/settings.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.settings+xml"/>
</Types>
"""

RELS_XML = """<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
</Relationships>
"""

DOC_RELS_XML = """<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/numbering" Target="numbering.xml"/>
  <Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/comments" Target="comments.xml"/>
  <Relationship Id="rId4" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/footnotes" Target="footnotes.xml"/>
  <Relationship Id="rId5" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/header" Target="header1.xml"/>
  <Relationship Id="rId6" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/footer" Target="footer1.xml"/>
  <Relationship Id="rId7" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/settings" Target="settings.xml"/>
  <Relationship Id="rId8" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/chart.png"/>
  <Relationship Id="rId9" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/seal.png"/>
</Relationships>
"""

SETTINGS_XML = """<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:settings xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:trackRevisions/>
  <w:defaultTabStop w:val="420"/>
  <w:characterSpacingControl w:val="compressPunctuation"/>
</w:settings>
"""

STYLES_XML = """<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:docDefaults>
    <w:rPrDefault>
      <w:rPr>
        <w:rFonts w:ascii="Times New Roman" w:eastAsia="FangSong" w:hAnsi="Times New Roman" w:cs="Times New Roman"/>
        <w:sz w:val="24"/>
        <w:szCs w:val="24"/>
        <w:color w:val="1A1C21"/>
      </w:rPr>
    </w:rPrDefault>
    <w:pPrDefault>
      <w:pPr>
        <w:spacing w:line="420" w:lineRule="exact" w:after="80"/>
      </w:pPr>
    </w:pPrDefault>
  </w:docDefaults>
  <w:style w:type="paragraph" w:default="1" w:styleId="Normal">
    <w:name w:val="Normal"/>
    <w:pPr>
      <w:spacing w:line="440" w:lineRule="exact" w:after="100"/>
    </w:pPr>
    <w:rPr>
      <w:rFonts w:ascii="Times New Roman" w:eastAsia="FangSong" w:hAnsi="Times New Roman"/>
      <w:sz w:val="28"/>
      <w:szCs w:val="28"/>
    </w:rPr>
  </w:style>
  <w:style w:type="paragraph" w:styleId="Heading1">
    <w:name w:val="heading 1"/>
    <w:basedOn w:val="Normal"/>
    <w:pPr>
      <w:keepNext/>
      <w:spacing w:before="220" w:after="120" w:line="420" w:lineRule="exact"/>
      <w:pBdr>
        <w:bottom w:val="single" w:sz="6" w:space="4" w:color="1E3A5F"/>
      </w:pBdr>
    </w:pPr>
    <w:rPr>
      <w:rFonts w:ascii="Arial" w:eastAsia="SimHei" w:hAnsi="Arial"/>
      <w:b/>
      <w:color w:val="1E3A5F"/>
      <w:sz w:val="32"/>
      <w:szCs w:val="32"/>
    </w:rPr>
  </w:style>
  <w:style w:type="paragraph" w:styleId="Heading2">
    <w:name w:val="heading 2"/>
    <w:basedOn w:val="Normal"/>
    <w:pPr>
      <w:keepNext/>
      <w:spacing w:before="160" w:after="80" w:line="400" w:lineRule="exact"/>
    </w:pPr>
    <w:rPr>
      <w:rFonts w:ascii="Times New Roman" w:eastAsia="KaiTi" w:hAnsi="Times New Roman"/>
      <w:b/>
      <w:color w:val="2B3346"/>
      <w:sz w:val="28"/>
      <w:szCs w:val="28"/>
    </w:rPr>
  </w:style>
  <w:style w:type="character" w:styleId="FootnoteReference">
    <w:name w:val="footnote reference"/>
    <w:rPr>
      <w:vertAlign w:val="superscript"/>
      <w:color w:val="335CBD"/>
    </w:rPr>
  </w:style>
</w:styles>
"""

NUMBERING_XML = """<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:numbering xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:abstractNum w:abstractNumId="1">
    <w:multiLevelType w:val="multilevel"/>
    <w:lvl w:ilvl="0">
      <w:start w:val="1"/>
      <w:numFmt w:val="chineseCountingThousand"/>
      <w:lvlText w:val="%1、"/>
      <w:lvlJc w:val="left"/>
      <w:pPr><w:ind w:left="480" w:hanging="480"/></w:pPr>
      <w:rPr><w:b/><w:color w:val="1E3A5F"/></w:rPr>
    </w:lvl>
    <w:lvl w:ilvl="1">
      <w:start w:val="1"/>
      <w:numFmt w:val="decimal"/>
      <w:lvlText w:val="%1.%2 "/>
      <w:lvlJc w:val="left"/>
      <w:pPr><w:ind w:left="720" w:hanging="360"/></w:pPr>
    </w:lvl>
    <w:lvl w:ilvl="2">
      <w:start w:val="1"/>
      <w:numFmt w:val="decimal"/>
      <w:lvlText w:val="(%3) "/>
      <w:lvlJc w:val="left"/>
      <w:pPr><w:ind w:left="1080" w:hanging="360"/></w:pPr>
    </w:lvl>
  </w:abstractNum>
  <w:num w:numId="1">
    <w:abstractNumId w:val="1"/>
  </w:num>
</w:numbering>
"""

COMMENTS_XML = """<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:comments xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:comment w:id="0" w:author="法务总监-陈律师" w:date="2026-12-20T10:32:00Z" w:initials="CL">
    <w:p><w:r><w:t>已按风控委员会决议将违约金上调至千分之一，并设定 15% 上限，请商务核对验收节点金额。</w:t></w:r></w:p>
  </w:comment>
  <w:comment w:id="1" w:author="财务审核-林主管" w:date="2026-12-20T11:05:00Z" w:initials="LZ">
    <w:p><w:r><w:t>请确认跨页表格中二期交付款 6% 增值税专票开票时点与验收单签署日一致。</w:t></w:r></w:p>
  </w:comment>
</w:comments>
"""

FOOTNOTES_XML = """<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:footnotes xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:footnote w:type="separator" w:id="-1">
    <w:p><w:r><w:separator/></w:r></w:p>
  </w:footnote>
  <w:footnote w:type="continuationSeparator" w:id="0">
    <w:p><w:r><w:continuationSeparator/></w:r></w:p>
  </w:footnote>
  <w:footnote w:id="1">
    <w:p>
      <w:r><w:rPr><w:rStyle w:val="FootnoteReference"/></w:rPr><w:footnoteRef/></w:r>
      <w:r><w:rPr><w:sz w:val="18"/><w:color w:val="555B66"/></w:rPr><w:t xml:space="preserve"> 依据《党政机关公文格式》（GB/T 9704-2012）及本司《重大算力采购内控指引（2026 修订版）》第 14 条执行。</w:t></w:r>
    </w:p>
  </w:footnote>
</w:footnotes>
"""

HEADER1_XML = """<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:hdr xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:p>
    <w:pPr>
      <w:jc w:val="right"/>
      <w:pBdr><w:bottom w:val="single" w:sz="4" w:space="3" w:color="9AA4B2"/></w:pBdr>
    </w:pPr>
    <w:r>
      <w:rPr><w:rFonts w:eastAsia="KaiTi"/><w:sz w:val="18"/><w:color w:val="5A6475"/></w:rPr>
      <w:t>内部机密 · 星云智算科技集团 2026 年度企业级算力与软件交付主框架协议</w:t>
    </w:r>
  </w:p>
</w:hdr>
"""

FOOTER1_XML = """<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:ftr xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:p>
    <w:pPr>
      <w:jc w:val="center"/>
      <w:pBdr><w:top w:val="single" w:sz="4" w:space="4" w:color="D0D7E2"/></w:pBdr>
    </w:pPr>
    <w:r><w:rPr><w:sz w:val="20"/><w:color w:val="44474F"/></w:rPr><w:t xml:space="preserve">— 第 </w:t></w:r>
    <w:r><w:fldChar w:fldCharType="begin"/></w:r>
    <w:r><w:instrText xml:space="preserve"> PAGE </w:instrText></w:r>
    <w:r><w:fldChar w:fldCharType="separate"/></w:r>
    <w:r><w:rPr><w:sz w:val="20"/><w:b/></w:rPr><w:t>2</w:t></w:r>
    <w:r><w:fldChar w:fldCharType="end"/></w:r>
    <w:r><w:rPr><w:sz w:val="20"/><w:color w:val="44474F"/></w:rPr><w:t xml:space="preserve"> 页 / 共 </w:t></w:r>
    <w:r><w:fldChar w:fldCharType="begin"/></w:r>
    <w:r><w:instrText xml:space="preserve"> NUMPAGES </w:instrText></w:r>
    <w:r><w:fldChar w:fldCharType="separate"/></w:r>
    <w:r><w:rPr><w:sz w:val="20"/><w:b/></w:rPr><w:t>3</w:t></w:r>
    <w:r><w:fldChar w:fldCharType="end"/></w:r>
    <w:r><w:rPr><w:sz w:val="20"/><w:color w:val="44474F"/></w:rPr><w:t xml:space="preserve"> 页 —</w:t></w:r>
  </w:p>
</w:ftr>
"""


def xml_escape(s: str) -> str:
    return (
        s.replace("&", "&amp;")
        .replace("<", "&lt;")
        .replace(">", "&gt;")
        .replace('"', "&quot;")
    )


def drawing_xml(rid: str, doc_pr_id: int, name: str, cx_emu: int, cy_emu: int) -> str:
    return f"""<w:drawing>
  <wp:inline distT="0" distB="0" distL="0" distR="0"
    xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing">
    <wp:extent cx="{cx_emu}" cy="{cy_emu}"/>
    <wp:docPr id="{doc_pr_id}" name="{xml_escape(name)}"/>
    <a:graphic xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
      <a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture">
        <pic:pic xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture">
          <pic:nvPicPr>
            <pic:cNvPr id="{doc_pr_id}" name="{xml_escape(name)}"/>
            <pic:cNvPicPr/>
          </pic:nvPicPr>
          <pic:blipFill>
            <a:blip r:embed="{rid}" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"/>
            <a:stretch><a:fillRect/></a:stretch>
          </pic:blipFill>
          <pic:spPr>
            <a:xfrm><a:off x="0" y="0"/><a:ext cx="{cx_emu}" cy="{cy_emu}"/></a:xfrm>
            <a:prstGeom prst="rect"><a:avLst/></a:prstGeom>
          </pic:spPr>
        </pic:pic>
      </a:graphicData>
    </a:graphic>
  </wp:inline>
</w:drawing>"""


def build_complex_table() -> str:
    """18-row financial & acceptance milestone table spanning Page 1 -> Page 2 with:
    - <w:tblHeader/> repeating deep-navy header
    - <w:cantSplit/> non-splitting rows
    - vertical merged cells (<w:vMerge/>)
    - horizontal merged summary rows (<w:gridSpan/>)
    - custom mixed border weights, zebra shading, right-aligned numbers, comment #1
    """
    rows_spec = [
        ("一、底座与安全", "restart", "M1.1 内网网关与零信任鉴权", "双活高可用 + 国密 SM4", "¥1,280,000", "已验收", "146C38"),
        ("一、底座与安全", "continue", "M1.2 审计日志与密级水印", "全链路留痕 + 脱敏回放", "¥640,000", "已验收", "146C38"),
        ("一、底座与安全", "continue", "M1.3 离线模型推理网关", "P99 延迟 ≤ 180ms", "¥920,000", "已验收", "146C38"),
        ("SUBTOTAL", None, "第一阶段小计（含 6% 增值税专票）", "", "¥2,840,000", "已结清", "1E3A5F"),
        ("二、核心办公引擎", "restart", "M2.1 严格版式 Word 协同核", "GB/T 9704 公文 + 修订", "¥1,650,000", "待复核", "8C5311"),
        ("二、核心办公引擎", "continue", "M2.2 纯 Go 电子表格公式核", "85+ 公式 + 原生 XLSX", "¥1,120,000", "已验收", "146C38"),
        ("二、核心办公引擎", "continue", "M2.3 演示文稿与 PPTX 导出", "16:9 宽屏 + 矢量母版", "¥780,000", "已验收", "146C38"),
        ("二、核心办公引擎", "continue", "M2.4 多人 30Hz 实时协同总线", "Hermite 插值 + 彩标", "¥890,000", "联调中", "335CBD"),
        ("SUBTOTAL", None, "第二阶段小计（验收后 15 个工作日付款）", "", "¥4,440,000", "执行中", "1E3A5F"),
        ("三、智能化交付", "restart", "M3.1 合同红线审阅 Agent", "原件字节级无损修订", "¥1,420,000", "开发中", "335CBD"),
        ("三、智能化交付", "continue", "M3.2 财报多表联动核对", "跨表公式自动稽核", "¥960,000", "开发中", "335CBD"),
        ("三、智能化交付", "continue", "M3.3 内网知识库与权限隔离", "部门级 ACL + 物理隔离", "¥1,080,000", "待启动", "6B6E77"),
        ("三、智能化交付", "continue", "M3.4 压测与等保三级复测", "500 并发 72 小时零故障", "¥520,000", "待启动", "6B6E77"),
        ("三、智能化交付", "continue", "M3.5 全员培训与驻场保障", "3 轮培训 + 12 个月维保", "¥440,000", "待启动", "6B6E77"),
        ("SUBTOTAL", None, "第三阶段小计（终验合格后支付尾款）", "", "¥4,420,000", "待验收", "1E3A5F"),
        ("GRAND", None, "合同含税总金额（大写：壹仟壹佰柒拾万元整）", "", "¥11,700,000", "总计", "C00000"),
    ]

    widths = [1800, 2700, 2200, 1300, 840]  # sum = 8840 dxa (~156mm printable width)
    grid = "".join(f'<w:gridCol w:w="{w}"/>' for w in widths)

    hdr_cells = ""
    for title, w, align in zip(
        ["交付阶段", "核心交付里程碑", "关键验收指标", "含税金额", "状态"],
        widths,
        ["center", "left", "left", "right", "center"],
    ):
        hdr_cells += f"""<w:tc>
          <w:tcPr>
            <w:tcW w:w="{w}" w:type="dxa"/>
            <w:shd w:val="clear" w:color="auto" w:fill="1E3A5F"/>
            <w:vAlign w:val="center"/>
          </w:tcPr>
          <w:p>
            <w:pPr><w:jc w:val="{align}"/><w:spacing w:before="60" w:after="60" w:line="280" w:lineRule="auto"/></w:pPr>
            <w:r><w:rPr><w:rFonts w:eastAsia="SimHei"/><w:b/><w:color w:val="FFFFFF"/><w:sz w:val="20"/></w:rPr><w:t>{title}</w:t></w:r>
          </w:p>
        </w:tc>"""

    body_rows = f"""<w:tr>
      <w:trPr><w:tblHeader/><w:cantSplit/></w:trPr>
      {hdr_cells}
    </w:tr>"""

    for idx, (stage, vm, name, kpi, amt, status, scolor) in enumerate(rows_spec):
        if stage in ("SUBTOTAL", "GRAND"):
            bg = "E8EEF7" if stage == "SUBTOTAL" else "FDECEC"
            bold_tag = "<w:b/>"
            comment_start = '<w:commentRangeStart w:id="1"/>' if idx == 8 else ""
            comment_end = '<w:commentRangeEnd w:id="1"/><w:r><w:commentReference w:id="1"/></w:r>' if idx == 8 else ""
            body_rows += f"""<w:tr>
              <w:trPr><w:cantSplit/></w:trPr>
              <w:tc>
                <w:tcPr>
                  <w:tcW w:w="{widths[0]+widths[1]+widths[2]}" w:type="dxa"/>
                  <w:gridSpan w:val="3"/>
                  <w:shd w:val="clear" w:color="auto" w:fill="{bg}"/>
                  <w:vAlign w:val="center"/>
                </w:tcPr>
                <w:p>
                  <w:pPr><w:jc w:val="left"/><w:spacing w:before="50" w:after="50" w:line="280" w:lineRule="auto"/></w:pPr>
                  {comment_start}<w:r><w:rPr><w:rFonts w:eastAsia="SimHei"/>{bold_tag}<w:color w:val="{scolor}"/><w:sz w:val="20"/></w:rPr><w:t>{xml_escape(name)}</w:t></w:r>{comment_end}
                </w:p>
              </w:tc>
              <w:tc>
                <w:tcPr><w:tcW w:w="{widths[3]}" w:type="dxa"/><w:shd w:val="clear" w:color="auto" w:fill="{bg}"/><w:vAlign w:val="center"/></w:tcPr>
                <w:p><w:pPr><w:jc w:val="right"/><w:spacing w:before="50" w:after="50" w:line="280" w:lineRule="auto"/></w:pPr><w:r><w:rPr>{bold_tag}<w:color w:val="{scolor}"/><w:sz w:val="20"/></w:rPr><w:t>{amt}</w:t></w:r></w:p>
              </w:tc>
              <w:tc>
                <w:tcPr><w:tcW w:w="{widths[4]}" w:type="dxa"/><w:shd w:val="clear" w:color="auto" w:fill="{bg}"/><w:vAlign w:val="center"/></w:tcPr>
                <w:p><w:pPr><w:jc w:val="center"/><w:spacing w:before="50" w:after="50" w:line="280" w:lineRule="auto"/></w:pPr><w:r><w:rPr>{bold_tag}<w:color w:val="{scolor}"/><w:sz w:val="19"/></w:rPr><w:t>{status}</w:t></w:r></w:p>
              </w:tc>
            </w:tr>"""
            continue

        bg = "FFFFFF" if idx % 2 == 0 else "F6F8FC"
        vmerge_tag = '<w:vMerge w:val="restart"/>' if vm == "restart" else "<w:vMerge/>"
        stage_txt = xml_escape(stage) if vm == "restart" else ""
        body_rows += f"""<w:tr>
          <w:trPr><w:cantSplit/></w:trPr>
          <w:tc>
            <w:tcPr><w:tcW w:w="{widths[0]}" w:type="dxa"/>{vmerge_tag}<w:shd w:val="clear" w:color="auto" w:fill="EEF2F9"/><w:vAlign w:val="center"/></w:tcPr>
            <w:p><w:pPr><w:jc w:val="center"/><w:spacing w:before="40" w:after="40" w:line="280" w:lineRule="auto"/></w:pPr><w:r><w:rPr><w:rFonts w:eastAsia="SimHei"/><w:b/><w:color w:val="1E3A5F"/><w:sz w:val="20"/></w:rPr><w:t>{stage_txt}</w:t></w:r></w:p>
          </w:tc>
          <w:tc>
            <w:tcPr><w:tcW w:w="{widths[1]}" w:type="dxa"/><w:shd w:val="clear" w:color="auto" w:fill="{bg}"/><w:vAlign w:val="center"/></w:tcPr>
            <w:p><w:pPr><w:spacing w:before="40" w:after="40" w:line="280" w:lineRule="auto"/></w:pPr><w:r><w:rPr><w:sz w:val="20"/></w:rPr><w:t>{xml_escape(name)}</w:t></w:r></w:p>
          </w:tc>
          <w:tc>
            <w:tcPr><w:tcW w:w="{widths[2]}" w:type="dxa"/><w:shd w:val="clear" w:color="auto" w:fill="{bg}"/><w:vAlign w:val="center"/></w:tcPr>
            <w:p><w:pPr><w:spacing w:before="40" w:after="40" w:line="280" w:lineRule="auto"/></w:pPr><w:r><w:rPr><w:sz w:val="19"/><w:color w:val="44474F"/></w:rPr><w:t>{xml_escape(kpi)}</w:t></w:r></w:p>
          </w:tc>
          <w:tc>
            <w:tcPr><w:tcW w:w="{widths[3]}" w:type="dxa"/><w:shd w:val="clear" w:color="auto" w:fill="{bg}"/><w:vAlign w:val="center"/></w:tcPr>
            <w:p><w:pPr><w:jc w:val="right"/><w:spacing w:before="40" w:after="40" w:line="280" w:lineRule="auto"/></w:pPr><w:r><w:rPr><w:sz w:val="20"/></w:rPr><w:t>{amt}</w:t></w:r></w:p>
          </w:tc>
          <w:tc>
            <w:tcPr><w:tcW w:w="{widths[4]}" w:type="dxa"/><w:shd w:val="clear" w:color="auto" w:fill="{bg}"/><w:vAlign w:val="center"/></w:tcPr>
            <w:p><w:pPr><w:jc w:val="center"/><w:spacing w:before="40" w:after="40" w:line="280" w:lineRule="auto"/></w:pPr><w:r><w:rPr><w:b/><w:color w:val="{scolor}"/><w:sz w:val="19"/></w:rPr><w:t>{status}</w:t></w:r></w:p>
          </w:tc>
        </w:tr>"""

    return f"""<w:tbl>
      <w:tblPr>
        <w:tblW w:w="8840" w:type="dxa"/>
        <w:tblBorders>
          <w:top w:val="single" w:sz="12" w:space="0" w:color="1E3A5F"/>
          <w:bottom w:val="single" w:sz="12" w:space="0" w:color="1E3A5F"/>
          <w:left w:val="single" w:sz="6" w:space="0" w:color="B8C4D4"/>
          <w:right w:val="single" w:sz="6" w:space="0" w:color="B8C4D4"/>
          <w:insideH w:val="single" w:sz="4" w:space="0" w:color="D5DCE6"/>
          <w:insideV w:val="dashed" w:sz="4" w:space="0" w:color="CBD4E1"/>
        </w:tblBorders>
        <w:tblCellMar>
          <w:top w:w="60" w:type="dxa"/><w:left w:w="100" w:type="dxa"/>
          <w:bottom w:w="60" w:type="dxa"/><w:right w:w="100" w:type="dxa"/>
        </w:tblCellMar>
      </w:tblPr>
      <w:tblGrid>{grid}</w:tblGrid>
      {body_rows}
    </w:tbl>"""


DOCUMENT_XML = f"""<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
            xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <w:body>
    <!-- 1. GB/T 9704 Red-Header Banner -->
    <w:p>
      <w:pPr>
        <w:jc w:val="center"/>
        <w:spacing w:before="0" w:after="100" w:line="680" w:lineRule="exact"/>
      </w:pPr>
      <w:r>
        <w:rPr>
          <w:rFonts w:eastAsia="Songti SC" w:ascii="Times New Roman"/>
          <w:b/>
          <w:color w:val="C00000"/>
          <w:spacing w:val="60"/>
          <w:sz w:val="56"/>
          <w:szCs w:val="56"/>
        </w:rPr>
        <w:t>星云智算科技集团文件</w:t>
      </w:r>
    </w:p>

    <!-- Document Number + Red Double Separator Line -->
    <w:p>
      <w:pPr>
        <w:jc w:val="center"/>
        <w:spacing w:before="20" w:after="240" w:line="360" w:lineRule="exact"/>
        <w:pBdr>
          <w:bottom w:val="double" w:sz="12" w:space="8" w:color="C00000"/>
        </w:pBdr>
      </w:pPr>
      <w:r>
        <w:rPr>
          <w:rFonts w:eastAsia="FangSong"/>
          <w:sz w:val="28"/>
          <w:color w:val="222222"/>
        </w:rPr>
        <w:t>星云字〔2026〕18 号　　　　　　签发人：林致远</w:t>
      </w:r>
    </w:p>

    <!-- Main Title -->
    <w:p>
      <w:pPr>
        <w:jc w:val="center"/>
        <w:spacing w:before="120" w:after="180" w:line="480" w:lineRule="exact"/>
      </w:pPr>
      <w:r>
        <w:rPr>
          <w:rFonts w:eastAsia="SimHei"/>
          <w:b/>
          <w:sz w:val="38"/>
          <w:color w:val="1A1C21"/>
        </w:rPr>
        <w:t>关于 2026 年度企业级算力底座与严格版式办公系统采购主框架协议的审批件</w:t>
      </w:r>
    </w:p>

    <!-- 2. Legal Callout Box (Left 4pt navy border + soft gray shading) -->
    <w:p>
      <w:pPr>
        <w:pBdr>
          <w:left w:val="single" w:sz="24" w:space="10" w:color="1E3A5F"/>
          <w:top w:val="single" w:sz="4" w:space="6" w:color="D5DCE6"/>
          <w:right w:val="single" w:sz="4" w:space="10" w:color="D5DCE6"/>
          <w:bottom w:val="single" w:sz="4" w:space="6" w:color="D5DCE6"/>
        </w:pBdr>
        <w:shd w:val="clear" w:color="auto" w:fill="F3F5FA"/>
        <w:ind w:left="160" w:right="160"/>
        <w:spacing w:before="80" w:after="180" w:line="380" w:lineRule="exact"/>
      </w:pPr>
      <w:r>
        <w:rPr><w:rFonts w:eastAsia="SimHei"/><w:b/><w:color w:val="1E3A5F"/><w:sz w:val="22"/></w:rPr>
        <w:t>【合规与密级提示】</w:t>
      </w:r>
      <w:r>
        <w:rPr><w:rFonts w:eastAsia="KaiTi"/><w:color w:val="333945"/><w:sz w:val="22"/></w:rPr>
        <w:t>本协议涉密等级为「商密二级」，须严格遵循纯内网物理隔离规范，</w:t>
      </w:r>
      <w:r>
        <w:rPr><w:rFonts w:eastAsia="KaiTi"/><w:b/><w:highlight w:val="yellow"/><w:color w:val="1A1C21"/><w:sz w:val="22"/></w:rPr>
        <w:t>严禁任何外部云端渲染或遥测数据出境</w:t>
      </w:r>
      <w:r>
        <w:rPr><w:rFonts w:eastAsia="KaiTi"/><w:color w:val="333945"/><w:sz w:val="22"/></w:rPr>
        <w:t>。本文档用于检验复杂 Word 样式（红头、编号、跨页合并表、修订、批注、脚注、印章）的排版保真度。</w:t>
      </w:r>
    </w:p>

    <!-- 3. Section 1: Numbering + First-line indent + Track Changes + Comment #0 + Footnote #1 -->
    <w:p>
      <w:pPr><w:pStyle w:val="Heading1"/></w:pPr>
      <w:r><w:t>第一条　合作范围、交付标准与违约责任修订</w:t></w:r>
    </w:p>

    <w:p>
      <w:pPr>
        <w:ind w:firstLine="560" w:firstLineChars="200"/>
        <w:spacing w:line="480" w:lineRule="exact" w:after="100"/>
      </w:pPr>
      <w:r>
        <w:rPr><w:rFonts w:eastAsia="FangSong"/><w:sz w:val="28"/></w:rPr>
        <w:t>甲乙双方本着平等互利原则，就甲方 2026 年度内网智能办公平台及严格版式文书系统建设达成一致。所有正式交付公文须满足版心 </w:t>
      </w:r>
      <w:r>
        <w:rPr><w:b/><w:u w:val="wave" w:color="C00000"/><w:color w:val="C00000"/><w:sz w:val="28"/></w:rPr>
        <w:t>156mm × 225mm（每页 22 行 × 28 字）</w:t>
      </w:r>
      <w:r>
        <w:rPr><w:rFonts w:eastAsia="FangSong"/><w:sz w:val="28"/></w:rPr>
        <w:t> 国家标准要求</w:t>
      </w:r>
      <w:r>
        <w:rPr><w:rStyle w:val="FootnoteReference"/></w:rPr>
        <w:footnoteReference w:id="1"/>
      </w:r>
      <w:r>
        <w:rPr><w:rFonts w:eastAsia="FangSong"/><w:sz w:val="28"/></w:rPr>
        <w:t>。</w:t>
      </w:r>
    </w:p>

    <!-- Multi-level automatic numbering + Word Native Track Changes + Comment #0 -->
    <w:p>
      <w:pPr><w:numPr><w:ilvl w:val="0"/><w:numId w:val="1"/></w:numPr></w:pPr>
      <w:r><w:rPr><w:rFonts w:eastAsia="SimHei"/><w:b/><w:sz w:val="26"/></w:rPr><w:t>验收与逾期违约条款（含法务原件修订痕迹）</w:t></w:r>
    </w:p>
    <w:p>
      <w:pPr><w:numPr><w:ilvl w:val="1"/><w:numId w:val="1"/></w:numPr></w:pPr>
      <w:commentRangeStart w:id="0"/>
      <w:r><w:rPr><w:sz w:val="26"/></w:rPr><w:t>若乙方未按里程碑节点完成阶段交付，每逾期一日，应按当期应付金额的</w:t></w:r>
      <w:del w:id="101" w:author="法务总监-陈律师" w:date="2026-12-20T10:30:00Z">
        <w:r><w:rPr><w:sz w:val="26"/></w:rPr><w:delText>每日万分之五</w:delText></w:r>
      </w:del>
      <w:ins w:id="102" w:author="法务总监-陈律师" w:date="2026-12-20T10:30:00Z">
        <w:r><w:rPr><w:sz w:val="26"/><w:b/></w:rPr><w:t>每日千分之一（累计不超过合同总价的 15%）</w:t></w:r>
      </w:ins>
      <w:r><w:rPr><w:sz w:val="26"/></w:rPr><w:t>向甲方支付逾期违约金。</w:t></w:r>
      <w:commentRangeEnd w:id="0"/>
      <w:r><w:commentReference w:id="0"/></w:r>
    </w:p>
    <w:p>
      <w:pPr><w:numPr><w:ilvl w:val="2"/><w:numId w:val="1"/></w:numPr></w:pPr>
      <w:r><w:rPr><w:sz w:val="24"/><w:color w:val="44474F"/></w:rPr><w:t>不可抗力事件导致延迟的，受影响方须在 48 小时内书面通知并提供有效证明文件。</w:t></w:r>
    </w:p>
    <w:p>
      <w:pPr><w:numPr><w:ilvl w:val="2"/><w:numId w:val="1"/></w:numPr></w:pPr>
      <w:r><w:rPr><w:sz w:val="24"/><w:color w:val="44474F"/></w:rPr><w:t>双方在桌面 Word 或内网协同工作台生成的修订记录均具同等合同效力。</w:t></w:r>
    </w:p>

    <!-- 4. Section 2: Complex Cross-Page Repeating-Header Merged-Cell Table -->
    <w:p>
      <w:pPr><w:pStyle w:val="Heading1"/></w:pPr>
      <w:r><w:t>第二条　分阶段交付里程碑与含税付款明细（跨页表头重复测试）</w:t></w:r>
    </w:p>

    {build_complex_table()}

    <!-- 5. Explicit Hard Page Break -> Page 3: Embedded Chart + Dual-Column Signature & Red Seal -->
    <w:p>
      <w:r><w:br w:type="page"/></w:r>
    </w:p>

    <w:p>
      <w:pPr><w:pStyle w:val="Heading1"/></w:pPr>
      <w:r><w:t>第三条　季度算力预算曲线图与双方签章页</w:t></w:r>
    </w:p>

    <w:p>
      <w:pPr><w:jc w:val="center"/><w:spacing w:before="80" w:after="60" w:line="240" w:lineRule="auto"/></w:pPr>
      <w:r>{drawing_xml("rId8", 1, "季度算力预算柱状图", 5200000, 1950000)}</w:r>
    </w:p>
    <w:p>
      <w:pPr><w:jc w:val="center"/><w:spacing w:before="0" w:after="200"/></w:pPr>
      <w:r><w:rPr><w:rFonts w:eastAsia="KaiTi"/><w:sz w:val="20"/><w:color w:val="5A6475"/></w:rPr><w:t>图 1：2026 年 Q1–Q4 阶段预算投入与算力产出对比（嵌入式高清 PNG 图表）</w:t></w:r>
    </w:p>

    <!-- Signature Block Table with Red Official Seal -->
    <w:tbl>
      <w:tblPr>
        <w:tblW w:w="8840" w:type="dxa"/>
        <w:tblBorders>
          <w:top w:val="single" w:sz="8" w:space="0" w:color="1E3A5F"/>
          <w:bottom w:val="single" w:sz="8" w:space="0" w:color="1E3A5F"/>
          <w:left w:val="single" w:sz="4" w:space="0" w:color="D0D7E2"/>
          <w:right w:val="single" w:sz="4" w:space="0" w:color="D0D7E2"/>
          <w:insideV w:val="single" w:sz="4" w:space="0" w:color="D0D7E2"/>
          <w:insideH w:val="none" w:sz="0" w:space="0" w:color="auto"/>
        </w:tblBorders>
        <w:tblCellMar><w:top w:w="140" w:type="dxa"/><w:left w:w="180" w:type="dxa"/><w:bottom w:w="140" w:type="dxa"/><w:right w:w="180" w:type="dxa"/></w:tblCellMar>
      </w:tblPr>
      <w:tblGrid><w:gridCol w:w="4420"/><w:gridCol w:w="4420"/></w:tblGrid>
      <w:tr>
        <w:tc>
          <w:tcPr><w:tcW w:w="4420" w:type="dxa"/><w:shd w:val="clear" w:color="auto" w:fill="FAFBFD"/></w:tcPr>
          <w:p><w:r><w:rPr><w:rFonts w:eastAsia="SimHei"/><w:b/><w:sz w:val="24"/></w:rPr><w:t>甲方（盖章）：星云智算科技集团</w:t></w:r></w:p>
          <w:p><w:r><w:rPr><w:sz w:val="22"/></w:rPr><w:t>授权代表签字：林致远</w:t></w:r></w:p>
          <w:p><w:r><w:rPr><w:sz w:val="22"/></w:rPr><w:t>签署日期：2026 年 12 月 20 日</w:t></w:r></w:p>
          <w:p><w:pPr><w:jc w:val="center"/><w:spacing w:line="240" w:lineRule="auto"/></w:pPr><w:r>{drawing_xml("rId9", 2, "合同专用章", 1350000, 1350000)}</w:r></w:p>
        </w:tc>
        <w:tc>
          <w:tcPr><w:tcW w:w="4420" w:type="dxa"/><w:shd w:val="clear" w:color="auto" w:fill="FAFBFD"/></w:tcPr>
          <w:p><w:r><w:rPr><w:rFonts w:eastAsia="SimHei"/><w:b/><w:sz w:val="24"/></w:rPr><w:t>乙方（盖章）：云帆数字技术有限公司</w:t></w:r></w:p>
          <w:p><w:r><w:rPr><w:sz w:val="22"/></w:rPr><w:t>授权代表签字：＿＿＿＿＿＿</w:t></w:r></w:p>
          <w:p><w:r><w:rPr><w:sz w:val="22"/></w:rPr><w:t>签署日期：2026 年 12 月 ＿＿ 日</w:t></w:r></w:p>
          <w:p><w:pPr><w:spacing w:before="280"/></w:pPr><w:r><w:rPr><w:sz w:val="20"/><w:color w:val="6B6E77"/></w:rPr><w:t>（本页无正文，为《2026 年度采购主框架协议》签署页）</w:t></w:r></w:p>
        </w:tc>
      </w:tr>
    </w:tbl>

    <!-- Section Properties: A4 + GB/T 9704 margins + titlePg (no header on page 1) + header1/footer1 -->
    <w:sectPr>
      <w:headerReference w:type="default" r:id="rId5"/>
      <w:footerReference w:type="default" r:id="rId6"/>
      <w:titlePg/>
      <w:pgSz w:w="11906" w:h="16838"/>
      <w:pgMar w:top="1800" w:right="1474" w:bottom="1650" w:left="1587" w:header="850" w:footer="850" w:gutter="0"/>
    </w:sectPr>
  </w:body>
</w:document>
"""


def main():
    with zipfile.ZipFile(OUT_DOCX, "w", zipfile.ZIP_DEFLATED) as zf:
        zf.writestr("[Content_Types].xml", CONTENT_TYPES_XML)
        zf.writestr("_rels/.rels", RELS_XML)
        zf.writestr("word/_rels/document.xml.rels", DOC_RELS_XML)
        zf.writestr("word/settings.xml", SETTINGS_XML)
        zf.writestr("word/styles.xml", STYLES_XML)
        zf.writestr("word/numbering.xml", NUMBERING_XML)
        zf.writestr("word/comments.xml", COMMENTS_XML)
        zf.writestr("word/footnotes.xml", FOOTNOTES_XML)
        zf.writestr("word/header1.xml", HEADER1_XML)
        zf.writestr("word/footer1.xml", FOOTER1_XML)
        zf.writestr("word/document.xml", DOCUMENT_XML)
        zf.writestr("word/media/chart.png", make_chart_png())
        zf.writestr("word/media/seal.png", make_red_seal_png())
    print(f"Generated {OUT_DOCX} ({os.path.getsize(OUT_DOCX)} bytes)")


if __name__ == "__main__":
    main()
