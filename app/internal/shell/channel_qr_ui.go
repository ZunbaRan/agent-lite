package shell

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/imbridge"
	"agentlite/internal/theme"
)

// ==================== QR CODE ENCODER ====================
//
// ISO/IEC 18004, byte mode, error correction level M (15% of the symbol may
// be unreadable), the smallest version that fits and the mask with the lowest
// penalty. Login links take version 5 to 10.

// qrMatrix is one symbol, without its quiet zone.
type qrMatrix struct {
	version int
	size    int
	mask    int
	dark    []bool // row by row
	fixed   []bool // finders, timing, alignment, format: not data
}

func (q *qrMatrix) at(x, y int) bool { return q.dark[y*q.size+x] }

func (q *qrMatrix) set(x, y int, dark bool) {
	q.dark[y*q.size+x], q.fixed[y*q.size+x] = dark, true
}

// Level M by version (index 0 unused): error correction codewords in a block,
// and blocks.
var (
	qrEccPerBlock = [41]int{0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26, 26, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28}
	qrBlocks      = [41]int{0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16, 17, 17, 18, 20, 21, 23, 25, 26, 28, 29, 31, 33, 35, 37, 38, 40, 43, 45, 47, 49}
)

var errQRTooLong = errors.New("the text is too long for a QR code")

// qrRawModules counts the modules of a version that hold data and error
// correction.
func qrRawModules(ver int) int {
	n := (16*ver+128)*ver + 64
	if ver >= 2 {
		align := ver/7 + 2
		n -= (25*align-10)*align - 55
		if ver >= 7 {
			n -= 36
		}
	}
	return n
}

func qrDataCodewords(ver int) int { return qrRawModules(ver)/8 - qrEccPerBlock[ver]*qrBlocks[ver] }

func qrCountBits(ver int) int {
	if ver < 10 {
		return 8
	}
	return 16
}

// encodeQR makes the symbol for text.
func encodeQR(text string) (*qrMatrix, error) {
	if text == "" {
		return nil, errors.New("nothing to encode")
	}
	ver := 1
	for ; ver <= 40; ver++ {
		if 4+qrCountBits(ver)+8*len(text) <= 8*qrDataCodewords(ver) {
			break
		}
	}
	if ver > 40 {
		return nil, errQRTooLong
	}
	q := &qrMatrix{version: ver, size: 17 + 4*ver}
	q.dark, q.fixed = make([]bool, q.size*q.size), make([]bool, q.size*q.size)
	q.drawPatterns()
	q.drawData(qrInterleave(ver, qrDataBytes(ver, text)))

	best := -1
	for m := range 8 {
		q.applyMask(m)
		q.drawFormat(m)
		if p := q.penalty(); best < 0 || p < best {
			best, q.mask = p, m
		}
		q.applyMask(m) // off again
	}
	q.applyMask(q.mask)
	q.drawFormat(q.mask)
	return q, nil
}

// qrDataBytes is the bit stream: mode, length, text, terminator, padding.
func qrDataBytes(ver int, text string) []byte {
	out := make([]byte, qrDataCodewords(ver))
	pos := 0
	put := func(v, n int) {
		for i := n - 1; i >= 0; i-- {
			if v>>i&1 != 0 {
				out[pos>>3] |= 0x80 >> (pos & 7)
			}
			pos++
		}
	}
	put(0b0100, 4)
	put(len(text), qrCountBits(ver))
	for i := range len(text) {
		put(int(text[i]), 8)
	}
	pos = (min(pos+4, 8*len(out)) + 7) / 8 // the terminator, to a whole byte
	for pad := byte(0xEC); pos < len(out); pos++ {
		out[pos] = pad
		pad ^= 0xEC ^ 0x11
	}
	return out
}

// gfMul multiplies in GF(2^8) modulo x^8+x^4+x^3+x^2+1.
func gfMul(a, b byte) byte {
	var p int
	for i := 7; i >= 0; i-- {
		p = p<<1 ^ (p>>7)*0x11D
		p ^= int(b>>i&1) * int(a)
	}
	return byte(p)
}

// qrRemainder is the Reed-Solomon error correction of data.
func qrRemainder(data []byte, n int) []byte {
	// The generator (x-1)(x-2)(x-4)…, without its leading 1.
	gen := make([]byte, n)
	gen[n-1] = 1
	root := byte(1)
	for range n {
		for j := range gen {
			gen[j] = gfMul(gen[j], root)
			if j+1 < n {
				gen[j] ^= gen[j+1]
			}
		}
		root = gfMul(root, 2)
	}
	rem := make([]byte, n)
	for _, b := range data {
		f := b ^ rem[0]
		copy(rem, rem[1:])
		rem[n-1] = 0
		for j := range rem {
			rem[j] ^= gfMul(gen[j], f)
		}
	}
	return rem
}

// qrInterleave cuts data into blocks, adds their error correction and weaves
// them together.
func qrInterleave(ver int, data []byte) []byte {
	blocks, ecc := qrBlocks[ver], qrEccPerBlock[ver]
	raw := qrRawModules(ver) / 8
	short := blocks - raw%blocks
	shortData := raw/blocks - ecc
	var parts, eccs [][]byte
	for i, k := 0, 0; i < blocks; i++ {
		n := shortData
		if i >= short {
			n++
		}
		parts = append(parts, data[k:k+n])
		eccs = append(eccs, qrRemainder(data[k:k+n], ecc))
		k += n
	}
	out := make([]byte, 0, raw)
	for i := range shortData + 1 {
		for _, p := range parts {
			if i < len(p) {
				out = append(out, p[i])
			}
		}
	}
	for i := range ecc {
		for _, e := range eccs {
			out = append(out, e[i])
		}
	}
	return out
}

func qrAlignment(ver int) []int {
	if ver == 1 {
		return nil
	}
	n := ver/7 + 2
	step := (ver*8 + n*3 + 5) / (n*4 - 4) * 2
	out := make([]int, n)
	out[0] = 6
	for i, p := n-1, 17+4*ver-7; i > 0; i, p = i-1, p-step {
		out[i] = p
	}
	return out
}

func (q *qrMatrix) drawPatterns() {
	n := q.size
	for i := range n {
		q.set(6, i, i%2 == 0)
		q.set(i, 6, i%2 == 0)
	}
	for _, c := range [][2]int{{3, 3}, {n - 4, 3}, {3, n - 4}} {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := c[0]+dx, c[1]+dy
				if x >= 0 && y >= 0 && x < n && y < n {
					d := max(dx, -dx, dy, -dy)
					q.set(x, y, d != 2 && d != 4)
				}
			}
		}
	}
	pos := qrAlignment(q.version)
	last := len(pos) - 1
	for i, cx := range pos {
		for j, cy := range pos {
			if i == 0 && j == 0 || i == 0 && j == last || i == last && j == 0 {
				continue // a finder is there
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					q.set(cx+dx, cy+dy, max(dx, -dx, dy, -dy) != 1)
				}
			}
		}
	}
	q.drawFormat(0) // keeps the places
	if q.version >= 7 {
		rem := q.version
		for range 12 {
			rem = rem<<1 ^ (rem>>11)*0x1F25
		}
		bits := q.version<<12 | rem
		for i := range 18 {
			a, b := n-11+i%3, i/3
			q.set(a, b, bits>>i&1 != 0)
			q.set(b, a, bits>>i&1 != 0)
		}
	}
}

// drawFormat writes level M and the mask, twice.
func (q *qrMatrix) drawFormat(mask int) {
	const levelM = 0b00
	data := levelM<<3 | mask
	rem := data
	for range 10 {
		rem = rem<<1 ^ (rem>>9)*0x537
	}
	bits := (data<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return bits>>i&1 != 0 }
	n := q.size
	for i := range 6 {
		q.set(8, i, bit(i))
	}
	q.set(8, 7, bit(6))
	q.set(8, 8, bit(7))
	q.set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		q.set(14-i, 8, bit(i))
	}
	for i := range 8 {
		q.set(n-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		q.set(8, n-15+i, bit(i))
	}
	q.set(8, n-8, true)
}

// dataPath calls f for every data module, in the order bits are laid.
func (q *qrMatrix) dataPath(f func(x, y int)) {
	n := q.size
	for right := n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		up := (right+1)&2 == 0
		for v := range n {
			y := v
			if up {
				y = n - 1 - v
			}
			for x := right; x > right-2; x-- {
				if !q.fixed[y*n+x] {
					f(x, y)
				}
			}
		}
	}
}

func (q *qrMatrix) drawData(words []byte) {
	i := 0
	q.dataPath(func(x, y int) {
		if i < 8*len(words) {
			q.dark[y*q.size+x] = words[i>>3]>>(7-i&7)&1 != 0
			i++
		}
	})
}

func qrMasked(mask, x, y int) bool {
	switch mask {
	case 0:
		return (x+y)%2 == 0
	case 1:
		return y%2 == 0
	case 2:
		return x%3 == 0
	case 3:
		return (x+y)%3 == 0
	case 4:
		return (x/3+y/2)%2 == 0
	case 5:
		return x*y%2+x*y%3 == 0
	case 6:
		return (x*y%2+x*y%3)%2 == 0
	}
	return ((x+y)%2+x*y%3)%2 == 0
}

// applyMask flips the data modules of a mask; twice is nothing.
func (q *qrMatrix) applyMask(mask int) {
	q.dataPath(func(x, y int) {
		if qrMasked(mask, x, y) {
			q.dark[y*q.size+x] = !q.dark[y*q.size+x]
		}
	})
}

// penalty rates how hard a symbol is to read, by the standard's four rules.
func (q *qrMatrix) penalty() int {
	n, total, darks := q.size, 0, 0
	finder := []bool{true, false, true, true, true, false, true}
	line := func(get func(i int) bool) {
		for i := 0; i < n; {
			j := i
			for j < n && get(j) == get(i) {
				j++
			}
			if j-i >= 5 {
				total += 3 + j - i - 5
			}
			i = j
		}
		light := func(from, to int) bool { // outside the symbol is light
			for i := max(from, 0); i < min(to, n); i++ {
				if get(i) {
					return false
				}
			}
			return true
		}
	next:
		for i := 0; i+7 <= n; i++ {
			for k, d := range finder {
				if get(i+k) != d {
					continue next
				}
			}
			if light(i-4, i) || light(i+7, i+11) {
				total += 40
			}
		}
	}
	for i := range n {
		line(func(k int) bool { return q.at(k, i) })
		line(func(k int) bool { return q.at(i, k) })
	}
	for y := range n {
		for x := range n {
			d := q.at(x, y)
			if d {
				darks++
			}
			if x+1 < n && y+1 < n && q.at(x+1, y) == d && q.at(x, y+1) == d && q.at(x+1, y+1) == d {
				total += 3
			}
		}
	}
	off := 20*darks - 10*n*n // twentieths away from one half
	return total + max(off, -off)/(n*n)*10
}

// ---------- On screen ----------

const (
	qrQuiet  = 4   // modules of white around a symbol, as readers need
	qrMaxDIP = 248 // the largest picture shown
)

// qrPicture is q as a bitmap, one pixel a module, with its quiet zone.
func qrPicture(q *qrMatrix) *image.Gray {
	n := q.size + 2*qrQuiet
	img := image.NewGray(image.Rect(0, 0, n, n))
	for i := range img.Pix {
		img.Pix[i] = 0xFF
	}
	for y := range q.size {
		for x := range q.size {
			if q.at(x, y) {
				img.SetGray(x+qrQuiet, y+qrQuiet, color.Gray{})
			}
		}
	}
	return img
}

// qrView is a symbol ready to show. Make it once per code, outside the view.
type qrView struct {
	text   string
	bitmap *ui.Bitmap
	side   float32
}

func newQRView(text string) (*qrView, error) {
	q, err := encodeQR(text)
	if err != nil {
		return nil, err
	}
	n := q.size + 2*qrQuiet
	// Whole DIPs a module, so that all modules are the same size.
	return &qrView{text: text, bitmap: ui.NewBitmap(qrPicture(q)).Pixelated(), side: float32(n * max(qrMaxDIP/n, 2))}, nil
}

// renderQR draws the code black on white in every skin: inverted codes do
// not scan everywhere.
func (s *Shell) renderQR(key string, v *qrView, label string) {
	ui.Box().Key(key).Style(
		style.Padding(6), style.Radius(12), style.Background(style.Hex("#FFFFFF")),
		style.BorderWidth(1), style.BorderColor(theme.Line), style.NoShrink(true),
	).Children(func() {
		ui.Image(v.bitmap).Label(label).Style(style.Width(v.side), style.Height(v.side))
	})
}

// ==================== QR LOGINS ====================

type qrPhase string

const (
	qrIdle      qrPhase = ""
	qrStarting  qrPhase = "starting"
	qrWaiting   qrPhase = "waiting"
	qrConfirmed qrPhase = "confirmed"
	qrExpired   qrPhase = "expired"
	qrFailed    qrPhase = "failed"
)

// qrLogin is one platform's setup by scanning. Main thread only.
type qrLogin struct {
	phase  qrPhase
	view   *qrView
	link   string
	err    string
	gen    int
	cancel context.CancelFunc
}

func (s *Shell) qrLoginFor(platform string) *qrLogin {
	st := extUI(s)
	if st.qr == nil {
		st.qr = map[string]*qrLogin{}
	}
	if st.qr[platform] == nil {
		st.qr[platform] = &qrLogin{}
	}
	return st.qr[platform]
}

func (s *Shell) cancelQRLogin(platform string) {
	l := s.qrLoginFor(platform)
	l.gen++
	if l.cancel != nil {
		l.cancel()
		l.cancel = nil
	}
	if l.phase == qrStarting || l.phase == qrWaiting {
		l.phase, l.view, l.link = qrIdle, nil, ""
	}
}

// beginQRLogin replaces a running setup of platform. onMain runs a change on
// the main thread, unless the setup was replaced or cancelled meanwhile.
func (s *Shell) beginQRLogin(platform string, life time.Duration) (ctx context.Context, onMain func(func(l *qrLogin))) {
	s.cancelQRLogin(platform)
	l := s.qrLoginFor(platform)
	l.phase, l.view, l.link, l.err = qrStarting, nil, "", ""
	gen := l.gen
	ctx, l.cancel = context.WithTimeout(context.Background(), life)
	s.invalidate()
	return ctx, func(change func(l *qrLogin)) {
		s.onMain(func() {
			if l.gen == gen {
				change(l)
			}
		})
	}
}

// show puts a code on screen. Without a symbol the link still opens.
func (l *qrLogin) show(link string) {
	l.phase, l.link, l.err = qrWaiting, link, ""
	v, err := newQRView(link)
	if l.view = v; err != nil {
		l.err = err.Error()
	}
}

func (l *qrLogin) fail(err error) {
	l.view, l.link, l.err = nil, "", ""
	if errors.Is(err, imbridge.ErrFeishuQRExpired) || errors.Is(err, imbridge.ErrWeixinQRExpired) || errors.Is(err, context.DeadlineExceeded) {
		l.phase = qrExpired
		return
	}
	l.phase, l.err = qrFailed, err.Error()
}

// startFeishuQR creates a Feishu/Lark bot by scanning, and saves it.
func (s *Shell) startFeishuQR(domain string) {
	register := extUI(s).feishuRegisterFn
	if register == nil {
		register = (&imbridge.FeishuOnboarding{Domain: domain, CLIDir: filepath.Join(s.agentDir, "bin"), Download: true}).Register
	}
	ctx, onMain := s.beginQRLogin(imbridge.PlatformFeishu, 15*time.Minute)
	go func() {
		app, err := register(ctx, func(qr imbridge.FeishuQR) { onMain(func(l *qrLogin) { l.show(qr.URL) }) })
		onMain(func(l *qrLogin) {
			if err != nil {
				l.fail(err)
				return
			}
			l.phase, l.view, l.link = qrConfirmed, nil, ""
			err := s.saveChannel(imbridge.PlatformFeishu, func(x *Settings) { adoptFeishuApp(&x.Feishu, app) })
			s.loadChannelForm(imbridge.PlatformFeishu, s.settings.get())
			if err != nil {
				l.err = err.Error()
			}
		})
	}()
}

// adoptFeishuApp puts a bot made by scanning into the stored configuration.
func adoptFeishuApp(c *imbridge.FeishuConfig, app imbridge.FeishuApp) {
	made := app.Config()
	c.Enabled, c.TransportMode = true, made.TransportMode
	c.AppID, c.AppSecret = made.AppID, made.AppSecret
	c.Domain = "feishu"
	if strings.EqualFold(made.Domain, "lark") {
		c.Domain = "lark"
	}
	for _, id := range made.AllowedOpenIDs {
		c.AllowedOpenIDs = withID(c.AllowedOpenIDs, id)
	}
}

// weixinLoginConfig is cfg with the place its login is kept, the same the hub
// uses.
func (s *Shell) weixinLoginConfig(cfg imbridge.WeChatConfig) imbridge.WeChatConfig {
	if dir := s.channelStateDir(); strings.TrimSpace(cfg.CredentialsPath) == "" && dir != "" {
		cfg.CredentialsPath = filepath.Join(dir, "weixin_credentials.json")
	}
	return cfg
}

func (s *Shell) weixinLoggedIn() (ownerID string, ok bool) {
	if s.settings == nil {
		return "", false
	}
	return imbridge.NewWeixinBridge(s.weixinLoginConfig(s.settings.get().WeChat)).LoggedIn()
}

// startWeixinQR logs a WeChat bot in by scanning. Whoever scans may write to
// it from then on.
func (s *Shell) startWeixinQR() {
	if s.settings == nil {
		return
	}
	bridge := imbridge.NewWeixinBridge(s.weixinLoginConfig(s.settings.get().WeChat))
	before, _ := bridge.LoggedIn()
	ctx, onMain := s.beginQRLogin(imbridge.PlatformWeChat, 10*time.Minute)
	go func() {
		err := pollWeixinLogin(ctx, bridge, func(link string) { onMain(func(l *qrLogin) { l.show(link) }) })
		onMain(func(l *qrLogin) {
			if err != nil {
				l.fail(err)
				return
			}
			l.phase, l.view, l.link = qrConfirmed, nil, ""
			owner, _ := bridge.LoggedIn()
			if before != "" && before != owner { // the bot changed hands
				if err := s.removeChannelOwner(imbridge.PlatformWeChat, before); err != nil {
					l.err = err.Error()
				}
			}
			s.settings.update(func(x *Settings) {
				x.WeChat.Enabled = true
				if before != owner {
					x.WeChat.AllowedUserIDs = slices.DeleteFunc(slices.Clone(x.WeChat.AllowedUserIDs), func(id string) bool { return id == before })
				}
				x.WeChat.AllowedUserIDs = withID(x.WeChat.AllowedUserIDs, owner)
			})
			// The running channel still holds the login before this one.
			if err := s.restartChannel(imbridge.PlatformWeChat); err != nil {
				l.err = err.Error()
			}
			s.loadChannelForm(imbridge.PlatformWeChat, s.settings.get())
			s.refreshChannelStatusSoon()
		})
	}()
}

// pollWeixinLogin shows one code and waits for its scan. The bridge saves the
// login (mode 0600) when it is confirmed.
func pollWeixinLogin(ctx context.Context, b *imbridge.WeixinBridge, show func(link string)) error {
	qr, err := b.StartQRLogin(ctx)
	if err != nil {
		return err
	}
	show(qr.Content)
	for failures := 0; ; {
		st, err := b.PollQRStatus(ctx, qr)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			if failures++; failures >= 3 {
				return err
			}
		case st == imbridge.WeixinQRConfirmed:
			return nil
		case st == imbridge.WeixinQRExpired:
			return imbridge.ErrWeixinQRExpired
		default:
			failures = 0
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

// openableLink reports whether link may be handed to the browser.
func openableLink(link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

type qrCardText struct {
	title, body, start, again, waiting, confirmed string
}

// renderQRLoginCard is the scan card Feishu and WeChat share. done says that
// a login exists already.
func (s *Shell) renderQRLoginCard(platform string, tx qrCardText, done bool, start func()) {
	l := s.qrLoginFor(platform)
	key := "ext-qr-" + platform
	s.consoleCard(key, func() {
		ui.Row().Style(style.Gap(18), style.Align(style.Center), style.Wrap(true), style.Width(style.Fill)).Children(func() {
			if l.phase == qrWaiting && l.view != nil {
				s.renderQR(key+"-code", l.view, tx.title)
			}
			ui.Column().Style(style.Grow(1), style.Basis(260), style.MinWidth(0), style.Gap(9)).Children(func() {
				ui.Text(tx.title).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(tx.body).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
				status, bg, fg := "", theme.SurfaceContainer, theme.Ink2
				switch l.phase {
				case qrStarting:
					status = s.tr("正在获取二维码…", "Getting a QR code…")
				case qrWaiting:
					status, bg, fg = tx.waiting, theme.WaitBg, theme.WaitFg
				case qrConfirmed:
					status, bg, fg = tx.confirmed, theme.OkBg, theme.OkFg
				case qrExpired:
					status, bg, fg = s.tr("二维码已过期，请刷新", "Expired — Refresh"), theme.WaitBg, theme.WaitFg
				case qrFailed:
					status, bg, fg = s.tr("未能完成", "Setup failed"), theme.ErrBg, theme.ErrFg
				}
				if status != "" {
					ui.Row().Key(key + "-status").Children(func() { s.consolePill(status, bg, fg) })
				}
				if l.err != "" {
					ui.Text(l.err).Key(key+"-error").Style(style.FontSize(12), style.TextColor(theme.ErrFg))
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
					switch l.phase {
					case qrStarting, qrWaiting:
						if link := l.link; link != "" {
							if openableLink(link) {
								s.consoleTintedBtn(key+"-open", s.tr("打开链接", "Open Link"), func() { s.teamOpenURL(link) })
							}
							s.consoleQuietBtn(key+"-copy", s.tr("复制链接", "Copy Link"), func() {
								s.copyText(link)
								s.consoleToast(s.tr("已复制链接", "Link copied"))
							})
						}
						s.consoleGhostBtn(key+"-cancel", s.tr("取消扫码", "Cancel"), func() {
							s.cancelQRLogin(platform)
							s.invalidate()
						})
					case qrExpired:
						s.consolePrimaryBtn(key+"-start", s.tr("刷新二维码", "Refresh QR Code"), start)
					default:
						if done {
							s.consoleQuietBtn(key+"-start", tx.again, start)
						} else {
							s.consolePrimaryBtn(key+"-start", tx.start, start)
						}
					}
				})
			})
		})
	})
}

// ==================== OWNER PAIRING & BLOCKED SENDERS ====================

// channelPairing is a code on screen. Main thread only.
type channelPairing struct {
	code    string
	expires time.Time
	owners  int // before, to tell a pairing from a code that ran out
	result  string
	failed  bool
	left    *ui.Signal[string]
	gen     int
}

func (s *Shell) pairingLeft(p *channelPairing) string {
	d := max(time.Until(p.expires), 0).Round(time.Second)
	return fmt.Sprintf(s.tr("%d:%02d 后失效", "expires in %d:%02d"), int(d.Minutes()), int(d.Seconds())%60)
}

func (s *Shell) pairingFor(platform string) *channelPairing {
	ext := chanHub(s)
	if ext.pairing[platform] == nil {
		ext.pairing[platform] = &channelPairing{left: ui.NewSignal("")}
	}
	return ext.pairing[platform]
}

func (s *Shell) startChannelPairing(platform string) {
	p := s.pairingFor(platform)
	p.gen++
	p.result, p.failed = "", false
	p.owners = len(s.channelOwners(platform))
	var err error
	if p.code, p.expires, err = s.openChannelPairing(platform); err != nil {
		p.code, p.result, p.failed = "", err.Error(), true
		s.invalidate()
		return
	}
	p.left.Set(s.pairingLeft(p))
	if s.panel != nil {
		go s.watchPairing(platform, p, p.gen)
	}
	s.invalidate()
}

// watchPairing counts a code down. The label follows a signal; the window is
// rebuilt only when the code is used or somebody new was turned away.
func (s *Shell) watchPairing(platform string, p *channelPairing, gen int) {
	blocked := len(s.blockedChannelSenders(platform))
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for range t.C {
		open, n := s.channelPairingOpen(platform), len(s.blockedChannelSenders(platform))
		over := make(chan bool, 1)
		s.onMainNoInv(func() {
			if p.gen != gen || p.code == "" {
				over <- true
				return
			}
			p.left.Set(s.pairingLeft(p))
			if !open || n != blocked {
				s.settlePairing(platform, p)
				s.invalidate()
			}
			over <- !open
		})
		if <-over {
			return
		}
		blocked = n
	}
}

// settlePairing notes how a code that is no longer open ended.
func (s *Shell) settlePairing(platform string, p *channelPairing) {
	if p.code == "" || s.channelPairingOpen(platform) {
		return
	}
	p.code = ""
	if len(s.channelOwners(platform)) > p.owners {
		p.result, p.failed = s.tr("✓ 配对成功，手机端现在可以直接发消息", "✓ Paired. You can message from your phone now"), false
	} else {
		p.result, p.failed = s.tr("配对码已失效，请重新生成", "The code is no longer valid. Generate a new one"), true
	}
}

// renderChannelAccessCard is the pairing and blocked-senders bar of every
// channel page.
func (s *Shell) renderChannelAccessCard(platform string) {
	p := s.pairingFor(platform)
	s.settlePairing(platform, p)
	st, on := s.channelStatus(platform)
	key := "ext-access-" + platform
	caption := func(t string) {
		ui.Text(t).Style(style.FontSize(11.5), style.LineHeight(1.5), style.TextColor(theme.Ink3))
	}
	s.consoleCard(key, func() {
		ui.Row().Style(style.Gap(14), style.Align(style.Center), style.Wrap(true), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Basis(280), style.MinWidth(0), style.Gap(3)).Children(func() {
				ui.Text(s.tr("机主配对", "Owner Pairing")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				caption(s.tr("生成配对码后，用手机把 6 位数字私聊发给机器人，即刻成为机主：可以发消息，也可以在手机上批准操作。", "Generate a code and send the 6 digits to the bot in a direct chat from your phone. You become an owner: you can message it and approve actions from there."))
				if platform == imbridge.PlatformEmail {
					caption(s.tr("邮件配对：新邮件的主题请留空，正文只写配对码。邮件身份较弱，不能远程批准操作。", "By email: leave the subject empty and write only the code. An email proves little, so it cannot approve actions."))
				}
				if !on || !st.Running {
					ui.Text(s.tr("渠道尚未运行，请先启用并保存，机器人才能收到配对码。", "This channel is not running. Enable and save it first, or the bot cannot receive the code.")).
						Key(key+"-off").Style(style.FontSize(11.5), style.TextColor(theme.WaitFg))
				}
			})
			if p.code != "" {
				ui.Column().Key(key+"-code").Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					ui.Text(p.code).Style(style.Font(mono), style.FontSize(26), style.FontWeight(700), style.LetterSpacing(5), style.TextColor(theme.Ink)).Selectable()
					ui.Text(p.left).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
				s.consoleQuietBtn(key+"-copy", s.tr("复制配对码", "Copy Code"), func() {
					s.copyText(p.code)
					s.consoleToast(s.tr("已复制配对码", "Code copied"))
				})
				s.consoleGhostBtn(key+"-cancel", s.tr("取消配对", "Cancel Pairing"), func() {
					if hub := s.runningHub(); hub != nil {
						hub.CancelPairing(platform)
					}
					p.gen++
					p.code, p.result = "", ""
					s.invalidate()
				})
			} else {
				s.consoleTintedBtn(key+"-pair", s.tr("生成 6 位配对码", "Generate 6-Digit Pairing Code"), func() { s.startChannelPairing(platform) })
			}
		})
		if p.result != "" {
			fg := theme.OkFg
			if p.failed {
				fg = theme.ErrFg
			}
			ui.Text(p.result).Key(key+"-result").Style(style.FontSize(12), style.TextColor(fg))
		}

		for _, id := range s.channelOwners(platform) {
			ui.Row().Key(key+"-owner-"+id).Style(style.Gap(8), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
				s.consolePill(s.tr("机主", "Owner"), theme.OkBg, theme.OkFg)
				ui.Text(id).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
				s.consoleMutedGhostBtn(key+"-unpair-"+id, s.tr("移除机主", "Remove"), true, func() {
					if err := s.removeChannelOwner(platform, id); err != nil {
						s.consoleToast(err.Error())
					}
					s.invalidate()
				})
			})
		}

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
		blocked := s.blockedChannelSenders(platform)
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
			ui.Text(s.tr("最近被拦截的发送者", "Recently Blocked Senders")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1))
			s.consoleGhostBtn(key+"-refresh", s.tr("刷新列表", "Refresh"), func() { s.invalidate() })
		})
		if len(blocked) == 0 {
			caption(s.tr("暂无。名单之外的人不会得到任何回复，会出现在这里等你放行。", "None. People who are not listed get no answer; they show up here for you to allow."))
			return
		}
		stored := Settings{}
		if s.settings != nil {
			stored = s.settings.get()
		}
		for _, b := range blocked[:min(len(blocked), 8)] {
			rowKey := key + "-blocked-" + b.ChatID + "-" + b.SenderID
			name := oneLine(b.Name, 40)
			if name == "" {
				name = b.SenderID
			}
			sub := b.SenderID
			if b.IsGroup {
				sub += " · " + s.tr("群 ", "group ") + b.ChatID
			}
			label, note := s.tr("允许", "Allow"), ""
			if _, chat := allowPlan(stored, b); chat != "" && b.IsGroup {
				label, note = s.tr("允许此群", "Allow Group"), s.tr("将允许此群", "admits this group")
			}
			ui.Row().Key(rowKey).Style(style.Gap(10), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(name).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
					ui.Text(strings.TrimSuffix(sub+" · "+b.At.Format("01-02 15:04")+" · "+note, " · ")).
						Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				s.consoleTintedBtn(rowKey+"-allow", label, func() {
					err := s.allowBlockedSender(b)
					if err != nil {
						s.consoleToast(err.Error())
						return
					}
					s.consoleToast(s.tr("已放行 ", "Allowed ") + name)
				})
			})
		}
	})
}
