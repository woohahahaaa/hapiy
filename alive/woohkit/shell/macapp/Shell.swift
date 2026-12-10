// Shell.swift — woohkit 通用 macOS 极简外壳：一个只打开本机服务的窗口。
//
// 用 WKWebView(系统自带 WebKit)而不是 Chrome:进程属于自己,程序坞/切换器
// 里显示的就是本应用图标，窗口没有浏览器工具栏。端口每次启动时从用户目录
// 下的 <PortRelPath> 读取，读不到退回 DefaultPort。
//
// 外观两个开关（kGlass / kFrameless，来自项目 alive/woohkit.json 的 shell 块）：
//   - kGlass：整窗一块透明玻璃——NSVisualEffectView(.hudWindow, behindWindow)
//     当底，WKWebView 透明叠在上面（做法照搬 Zen Browser 的 macOS 实现
//     ZenWindowMaterialView）。页面自己用半透明背景（rgba/transparent）就能
//     透出玻璃；页面不透明时玻璃只在标题栏/露出处显形。
//   - kFrameless：隐藏标题栏只剩红绿灯。顶部留出 kDragHeight px 的空白带（来自
//     woohkit.json 的 shell.dragHeight），页面从它下方开始；这条带子就是我们的
//     「标题栏」（DragBandView），鼠标自己处理：按下按住挪 = 拖窗（performDrag），
//     双击 = 系统设置里「双击标题栏」的动作（默认最大化/还原）；颜色跟着页面顶部
//     实际显示的颜色走（左右两处，侧栏布局就是两段；bgScript 报给外壳，页面不用改）；
//     页面全透明时它保持毛玻璃。fullSizeContentView 的隐形标题栏那 28px 实际拖不动
//     （WKWebView 把鼠标事件全吃了），所以 kFrameless 时还会注入 drag script：
//     顶部 40px 的非交互处按住挪 = 原生 performDrag 拖窗，双击 = 同一个双击动作
//     （下文的 dragScript / DragBroker）。
//
// 本文件只写通用逻辑；应用名/端口/主题色/外观来自构建时生成的 Config.swift
// （shell/macapp/build.sh），项目不要去改这里。

import Cocoa
import WebKit

// 透明 WKWebView：underPageBackgroundColor 永远返回 clear（WebKit 每次导航后
// 会重设它），配合 drawsBackground=false 让页面底色透明，玻璃才能透出来。
final class GlassWebView: WKWebView {
    override var underPageBackgroundColor: NSColor? {
        get { .clear }
        set { }
    }
}

/// 双击「标题栏」（顶部留白带）时执行的动作：跟随系统设置「双击窗口标题栏时」
/// ——最大化（默认）/ 最小化 / 无动作。macOS 上「最大化」= performZoom
/// （跟绿色按钮一样填满可视区、不进全屏）。页面顶部那 40px 的双击（dragScript）
/// 也走这里，两处行为一致。
func performTitlebarDoubleClick(on window: NSWindow?) {
    guard let window = window else { return }
    switch UserDefaults.standard.string(forKey: "AppleActionOnDoubleClick") {
    case "Minimize": window.miniaturize(nil)
    case "None":     break
    default:         window.performZoom(nil)
    }
}

/// DragBandView — 无边框时顶部那 kDragHeight px 的留白带（页面让开的一段）：
/// 它就是我们替掉原生标题栏的那条「标题栏」，鼠标自己处理：按下按住挪 = 拖窗
/// （performDrag），双击 = 系统设置里「双击标题栏」的动作（默认最大化/还原）。
/// 之前靠 mouseDownCanMoveWindow 让 AppKit 拖窗，那种走法收不到双击 —— 带子上
/// 双击一直没反应（页面里那 40px 的双击是 dragScript 另外管的，所以「别的地方行」）。
/// 颜色是页面自己报的（bgScript → DragBroker → applyBandColor）：顶部左、右两处
/// 实际显示的颜色（侧栏布局就是「左段侧栏色 + 右段内容色」，见 bandSplit），
/// 半透明底色（玻璃）照原样带 alpha 叠在毛玻璃上；页面没底色就什么都不画，
/// 让下面的毛玻璃透出来。
final class DragBandView: NSView {
    var bandColor: NSColor? {
        didSet { needsDisplay = true }
    }
    /// 第二段（分界右侧）的颜色；和第一段相同就不需要它。
    var bandColor2: NSColor? {
        didSet { needsDisplay = true }
    }
    /// 分界位置（0-1 的宽度比例）；1 = 整条一个色。
    var bandSplit: CGFloat = 1 {
        didSet { needsDisplay = true }
    }
    // 自己处理鼠标（见类注释）：不再交给 AppKit 的窗口背景拖动，因为它不认双击。
    override var mouseDownCanMoveWindow: Bool { false }
    override var isOpaque: Bool {
        (bandColor?.alphaComponent ?? 0) >= 1 && (bandColor2?.alphaComponent ?? 1) >= 1
    }

    /// 非激活时也接受第一下点击（跟真标题栏一样，不然要先点一下激活窗口）。
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }

    // 上一次按下（时间 + 位置）：用来自己再判一次双击，见 mouseDown。
    private var lastDownTime: TimeInterval = 0
    private var lastDownPoint = NSPoint.zero

    override func mouseDown(with event: NSEvent) {
        let now = event.timestamp
        let point = event.locationInWindow
        // 双击 = 系统设置里「双击标题栏」的动作。优先信 AppKit 给的 clickCount；
        // 但它只有在两次点击都按「窗口拖拽」以外的方式送来时才累加，而第一次按下
        // 已经进了 performDrag，真实鼠标的双击有可能被算成两次单击 —— 所以再用
        // 「时间 + 位置」自己判一次（系统双击间隔内、几乎同一处），保证双击一定生效。
        var isDouble = event.clickCount == 2
        if !isDouble, lastDownTime > 0,
           now - lastDownTime < NSEvent.doubleClickInterval,
           hypot(point.x - lastDownPoint.x, point.y - lastDownPoint.y) < 4 {
            isDouble = true
        }
        lastDownTime = now
        lastDownPoint = point
        if isDouble {
            shellDebug("band 双击（clickCount=\(event.clickCount)）→ 双击标题栏动作")
            performTitlebarDoubleClick(on: window)
            return
        }
        window?.performDrag(with: event)
    }

    override func draw(_ dirtyRect: NSRect) {
        let w = bounds.width, h = bounds.height
        guard w > 0, h > 0 else { return }
        var cut = w
        if (bandColor2?.alphaComponent ?? 0) > 0 {
            cut = max(0, min(1, bandSplit)) * w
        }
        if let color = bandColor, color.alphaComponent > 0, cut > 0 {
            color.setFill()
            NSRect(x: 0, y: 0, width: cut, height: h).fill()
        }
        if cut < w, let color = bandColor2, color.alphaComponent > 0 {
            color.setFill()
            NSRect(x: cut, y: 0, width: w - cut, height: h).fill()
        }
    }
}

/// 在容器顶部铺一条高 kDragHeight 的拖动挡带（webView 已经让开这一段）。
func makeDragBand(in container: NSView) -> DragBandView {
    let band = DragBandView(frame: .zero)
    band.translatesAutoresizingMaskIntoConstraints = false
    container.addSubview(band)
    NSLayoutConstraint.activate([
        band.leadingAnchor.constraint(equalTo: container.leadingAnchor),
        band.trailingAnchor.constraint(equalTo: container.trailingAnchor),
        band.topAnchor.constraint(equalTo: container.topAnchor),
        band.heightAnchor.constraint(equalToConstant: CGFloat(kDragHeight)),
    ])
    return band
}

/// shellDebug — WOOHKIT_SHELL_DEBUG=1 时打一行日志（排查壳行为用）。
/// 走 stderr：它不带缓冲，重定向到文件也立刻能看到。
func shellDebug(_ text: String) {
    if ProcessInfo.processInfo.environment["WOOHKIT_SHELL_DEBUG"] != nil {
        fputs("[shell] \(text)\n", stderr)
    }
}

/// 本机服务地址：端口文件优先（alive 启动时写的实际端口），读不到退回默认端口。
func localConsoleURL() -> URL {
    let portFile = FileManager.default.homeDirectoryForCurrentUser
        .appendingPathComponent(kPortRelPath)
    if let raw = try? String(contentsOf: portFile, encoding: .utf8),
       let port = Int(raw.trimmingCharacters(in: .whitespacesAndNewlines)),
       port > 0, port < 65536 {
        return URL(string: "http://127.0.0.1:\(port)/")!
    }
    return URL(string: "http://127.0.0.1:\(kDefaultPort)/")!
}

func isLocalURL(_ url: URL) -> Bool {
    guard let host = url.host else { return false }
    return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

/// 外壳「内部」的地址：本机，或 shell.url 预设的那个站（含 file:// 单页）。
/// 内部的留在窗口里；外部的交给系统浏览器。
func isInternalURL(_ url: URL) -> Bool {
    if isLocalURL(url) { return true }
    guard !kAppUrl.isEmpty, let preset = URL(string: kAppUrl) else { return false }
    if preset.scheme == "file" { return url.scheme == "file" }
    guard let host = url.host, let presetHost = preset.host else { return false }
    return url.scheme == preset.scheme && host == presetHost
}

// dragScript — 顶部拖动带：注入到每个页面，netscape 没有的东西：
//   - 顶部 40px 内按下+挪 ≥4px 且目标不含交互元素 → 通知外壳 performDrag；
//   - 挪了才算拖（只点一下不通知，页面自己的按钮/标签点击不受影响）；
//   - 双击拖动带 = 最大化/还原（照原生标题栏的双击惯例）；
//   - 页面不想要某处被拖：给元素加 class="no-drag"（或 data-no-drag）。
let dragScript = """
(function () {
  if (window.__dragHook) return; window.__dragHook = 1;
  var BAND = 40, MOVE = 4;
  var IGNORE = 'button,a,input,select,textarea,video,iframe,canvas,label,[role=button],'
    + '[role=slider],[role=tab],[draggable=true],[contenteditable=true],[onclick],'
    + '.no-drag,[data-no-drag]';
  var down = null;
  function webkit() { return window.webkit && window.webkit.messageHandlers.drag; }
  function say(kind) { var w = webkit(); if (w) w.postMessage({ kind: kind }); }
  window.addEventListener('mousedown', function (e) {
    down = null;
    if (e.button !== 0) return;
    if (e.shiftKey || e.metaKey || e.ctrlKey || e.altKey) return;
    if (e.clientY > BAND) return;
    var t = e.target;
    if (!(t instanceof Element)) return;
    if (t.closest(IGNORE)) return;
    down = { x: e.clientX, y: e.clientY };
  }, true);
  window.addEventListener('mousemove', function (e) {
    if (!down || e.buttons === 0) return;
    var dx = e.clientX - down.x, dy = e.clientY - down.y;
    if (dx * dx + dy * dy < MOVE * MOVE) return;
    down = null;
    say('drag');
  }, true);
  window.addEventListener('mouseup', function () { down = null; }, true);
  window.addEventListener('dblclick', function (e) {
    if (e.button !== 0 || e.clientY > BAND) return;
    var t = e.target;
    if (t instanceof Element && t.closest(IGNORE)) return;
    say('dblclick');
  }, true);
})();
"""

// bgScript — 顶部留白带的颜色：读页面顶部实际显示的颜色报给外壳，让留白带跟页面
// 同色——页面不用为它做任何事。报两段：顶部左边（elementFromPoint(1,1) 往上找
// 到第一个有底色的元素）和顶部右边（(w-2,1) 同理），加一个分界 x（左侧元素的
// 右边缘）——侧栏布局就是「左段侧栏色 + 右段内容色」，左右同色就整条一个色。
// 颜色用 1x1 canvas 归一化：oklch/rgba/#hex 什么写法都能拿到准确的 sRGB 数字
// （半透明的也照原样带 alpha，外壳叠在毛玻璃上就得到和页面一样的效果）。
// 没底色就退回 html/body（再退「盖住大半个视口」的元素）；全透明报空 = 保持玻璃。
// 主题切换（改 html/body 的 class/style/data-theme）会重报；2 秒兜底扫一次。
let bgScript = """
(function () {
  if (window.__bgHook) return; window.__bgHook = 1;
  var cv = document.createElement('canvas');
  cv.width = cv.height = 1;
  var cx = cv.getContext('2d');
  function rgbaOf(color) {
    if (!color || color === 'transparent') return null;
    cx.clearRect(0, 0, 1, 1);
    cx.fillStyle = '#00000000';
    cx.fillStyle = color;               // 非法颜色会被忽略，画出来仍是全透明
    cx.fillRect(0, 0, 1, 1);
    var d = cx.getImageData(0, 0, 1, 1).data;
    if (d[3] === 0) return null;
    return { r: d[0], g: d[1], b: d[2], a: Math.round(d[3] / 2.55) / 100 };
  }
  function sameColor(a, b) {
    if (!a || !b) return a === b;
    return a.r === b.r && a.g === b.g && a.b === b.b && a.a === b.a;
  }
  function ownBg(el) {
    return (el && el.nodeType === 1) ? rgbaOf(getComputedStyle(el).backgroundColor) : null;
  }
  function effectiveBg(el) {             // 往上找第一个有底色的：就是那儿实际显示的颜色
    while (el && el.nodeType === 1) {
      var c = ownBg(el);
      if (c) return c;
      el = el.parentElement;
    }
    return null;
  }
  function backdrop() {
    var area = window.innerWidth * window.innerHeight;
    var queue = [document.body || document.documentElement], n = 0;
    while (queue.length && n++ < 400) {
      var el = queue.shift();
      if (!(el && el.nodeType === 1)) continue;
      var c = rgbaOf(getComputedStyle(el).backgroundColor);
      if (c) {
        var r = el.getBoundingClientRect();
        if (r.width * r.height >= area * 0.6) return c;
      }
      for (var i = 0; i < el.children.length; i++) queue.push(el.children[i]);
    }
    return null;
  }
  function pageBg() {
    return rgbaOf(getComputedStyle(document.body).backgroundColor)
        || rgbaOf(getComputedStyle(document.documentElement).backgroundColor)
        || backdrop();
  }
  function pick() {
    var w = window.innerWidth, base = pageBg();
    var lEl = w > 2 ? document.elementFromPoint(1, 1) : null;
    var rEl = w > 3 ? document.elementFromPoint(w - 2, 1) : null;
    var left = effectiveBg(lEl) || base;
    var right = effectiveBg(rEl) || left;
    var split = 1;                      // 1 = 整条一个色
    if (!sameColor(left, right) && lEl && lEl !== rEl) {
      var rr = lEl.getBoundingClientRect().right / w;
      split = Math.max(0.02, Math.min(1, rr));
    }
    return { left: left, right: right, split: split };
  }
  var last = null;
  function trySay() {
    try {
      if (!document.body) return;
      var w = window.webkit && window.webkit.messageHandlers.drag;
      if (!w) return;
      var p = pick();
      var L = p.left, R = p.right || p.left;
      var key = L ? [L.r, L.g, L.b, L.a, R.r, R.g, R.b, R.a, p.split].join(',') : 'none';
      if (key === last) return;
      last = key;
      if (L) {
        w.postMessage({ kind: 'bg', r: L.r, g: L.g, b: L.b, a: L.a,
                        r2: R.r, g2: R.g, b2: R.b, a2: R.a, x: p.split });
      } else {
        w.postMessage({ kind: 'bg' });
      }
    } catch (e) { }
  }
  trySay();
  document.addEventListener('DOMContentLoaded', trySay);
  window.addEventListener('load', trySay);
  try {
    var obs = new MutationObserver(trySay);
    obs.observe(document.documentElement, { attributes: true, attributeFilter: ['class', 'style', 'data-theme'] });
    document.addEventListener('DOMContentLoaded', function () {
      if (document.body) {
        obs.observe(document.body, { attributes: true, attributeFilter: ['class', 'style', 'data-theme'] });
      }
    });
  } catch (e) { }
  setInterval(trySay, 2000);
})();
"""


/// DragBroker — dragScript 消息中转：userContentController 强持有 broker，
/// broker 弱持有窗口控制器（双向都不兜死）。WKScriptMessageHandler 要求 @objc。
final class DragBroker: NSObject, WKScriptMessageHandler {
    weak var target: MainWindowController?

    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        guard message.name == "drag" else { return }
        // 消息回调本就在主线程（WKScriptMessageHandler 文档保证），转发即可。
        target?.didReceiveDragMessage(message)
    }
}

/// 活着的窗口控制器（window.open 出来的新窗口也要被持有）。
var controllers: [MainWindowController] = []

final class MainWindowController: NSWindowController, NSWindowDelegate, WKUIDelegate, WKNavigationDelegate {
    let webView: WKWebView
    private var retries = 0
    private var currentURL: URL = localConsoleURL()
    /// 顶部拖动挡带（无边框 + kDragHeight>0 才有）：颜色由页面报来（applyBandColor）。
    private var dragBand: DragBandView?

    init(initialURL: URL? = nil) {
        let config = WKWebViewConfiguration()
        // kFrameless 才需要注入拖动带（见文件头）；原生标题栏模式系统本来就能拖。
        // broker 现在建（init 里局部量，userContentController 强持有它），target
        // 等 super.init 之后再补（Swift 不让 super.init 前碰 self）。
        let broker = DragBroker()
        if kFrameless {
            config.userContentController.add(broker, name: "drag")
            config.userContentController.addUserScript(
                WKUserScript(source: dragScript, injectionTime: .atDocumentStart, forMainFrameOnly: true))
            if kDragHeight > 0 {
                // 留白带的颜色跟着页面 html/body 的底色走（见 bgScript）。
                config.userContentController.addUserScript(
                    WKUserScript(source: bgScript, injectionTime: .atDocumentStart, forMainFrameOnly: true))
            }
        }
        let wv: WKWebView
        if kGlass {
            wv = GlassWebView(frame: NSRect(x: 0, y: 0, width: 1380, height: 880), configuration: config)
            // drawsBackground 是 WKWebView 的私有 KVC 开关，业界通用做法；
            // 只靠 underPageBackgroundColor 挡不住 WebKit 自己的底色。
            wv.setValue(false, forKey: "drawsBackground")
        } else {
            wv = WKWebView(frame: NSRect(x: 0, y: 0, width: 1380, height: 880), configuration: config)
        }
        webView = wv

        var style: NSWindow.StyleMask = [.titled, .closable, .miniaturizable, .resizable]
        // fullSizeContentView：内容铺到标题栏底下。无边框时页面顶到红绿灯下面
        // （那 28px 是拖窗口区）；原生标题栏 + 毛玻璃时玻璃要铺到标题栏底下，
        // 页面本身用 safe area 让开标题栏高度。
        if kFrameless || kGlass { style.insert(.fullSizeContentView) }

        let win = NSWindow(contentRect: wv.frame,
                           styleMask: style,
                           backing: .buffered,
                           defer: false)
        win.title = kAppName
        win.minSize = NSSize(width: 720, height: 480)
        win.appearance = NSAppearance(named: .darkAqua)
        // WKWebView 布局之外空白处（玻璃/背景露出处）按下可以挪窗；web 内容
        // 自己吞事件的区域走不了这条路，靠 dragScript 兜。
        win.isMovableByWindowBackground = true

        let theme = NSColor(calibratedRed: CGFloat(kThemeRed) / 255.0,
                            green: CGFloat(kThemeGreen) / 255.0,
                            blue: CGFloat(kThemeBlue) / 255.0,
                            alpha: 1)

        if kFrameless {
            // 无边框：标题栏只留红绿灯，正文从底下透出。
            win.titleVisibility = .hidden
            win.titlebarAppearsTransparent = true
            win.titlebarSeparatorStyle = .none
        }

        if kGlass {
            // 毛玻璃：窗口本身透明，内容全在 NSVisualEffectView 上。
            win.isOpaque = false
            win.backgroundColor = .clear
            if !kFrameless { win.titlebarAppearsTransparent = true }

            let effect = NSVisualEffectView(frame: NSRect(origin: .zero, size: wv.frame.size))
            effect.material = .hudWindow                 // Zen 默认材质
            effect.blendingMode = .behindWindow          // 采样窗口背后的桌面
            effect.state = .followsWindowActiveState     // 非激活时跟随系统变暗
            effect.autoresizingMask = [.width, .height]

            // 无边框：页面从顶部 kDragHeight px 的空白带下面开始（那带是玻璃 +
            // 拖窗口区）；原生标题栏：页面让开标题栏（safe area 就是标题栏高度），
            // 玻璃仍铺到标题栏底下。
            wv.translatesAutoresizingMaskIntoConstraints = false
            effect.addSubview(wv)
            var constraints = [
                wv.leadingAnchor.constraint(equalTo: effect.leadingAnchor),
                wv.trailingAnchor.constraint(equalTo: effect.trailingAnchor),
                wv.bottomAnchor.constraint(equalTo: effect.bottomAnchor),
            ]
            if kFrameless {
                constraints.append(wv.topAnchor.constraint(equalTo: effect.topAnchor,
                                                           constant: CGFloat(kDragHeight)))
            } else {
                constraints.append(wv.topAnchor.constraint(equalTo: effect.safeAreaLayoutGuide.topAnchor))
            }
            NSLayoutConstraint.activate(constraints)
            win.contentView = effect
            if kFrameless && kDragHeight > 0 { dragBand = makeDragBand(in: effect) }
        } else {
            // 不透明：一个主题色容器当底，加载瞬间不闪灰/白。无边框时页面从顶部
            // kDragHeight px 的空白带下面开始（那带是主题色 + 拖窗口区）。
            win.backgroundColor = theme
            win.titlebarAppearsTransparent = true
            let container = NSView(frame: NSRect(origin: .zero, size: wv.frame.size))
            container.autoresizingMask = [.width, .height]
            container.wantsLayer = true
            container.layer?.backgroundColor = theme.cgColor
            wv.translatesAutoresizingMaskIntoConstraints = false
            container.addSubview(wv)
            var constraints = [
                wv.leadingAnchor.constraint(equalTo: container.leadingAnchor),
                wv.trailingAnchor.constraint(equalTo: container.trailingAnchor),
                wv.bottomAnchor.constraint(equalTo: container.bottomAnchor),
            ]
            if kFrameless {
                constraints.append(wv.topAnchor.constraint(equalTo: container.topAnchor,
                                                           constant: CGFloat(kDragHeight)))
            } else {
                constraints.append(wv.topAnchor.constraint(equalTo: container.topAnchor))
            }
            NSLayoutConstraint.activate(constraints)
            win.contentView = container
            if kFrameless && kDragHeight > 0 { dragBand = makeDragBand(in: container) }
        }

        win.isReleasedWhenClosed = false
        win.center()
        super.init(window: win)
        broker.target = self

        win.delegate = self
        wv.uiDelegate = self
        wv.navigationDelegate = self
        wv.allowsMagnification = true
        if let start = initialURL {
            load(start)
        } else {
            resolveStartupURL()
        }
    }

    required init?(coder: NSCoder) { nil }

    private func load(_ url: URL) {
        currentURL = url
        webView.load(URLRequest(url: url))
    }

    /// 开机决定打开哪个地址：shell.url 预设先探一次（4 秒），通就用它，
    /// 不通退回本机服务。**不能**在窗口里来回切：WKWebView 在 SSL 失败之后
    /// 再 load 会卡住（实测回调都不再触发），所以这件事只在启动时做一次。
    private func resolveStartupURL() {
        guard !kAppUrl.isEmpty, let preset = URL(string: kAppUrl) else {
            load(localConsoleURL())
            return
        }
        if preset.scheme == "file" {          // 本地单页：直接开，不用探
            load(preset)
            return
        }
        var probe = URLRequest(url: preset)
        probe.timeoutInterval = 4
        probe.cachePolicy = .reloadIgnoringLocalCacheData
        URLSession.shared.dataTask(with: probe) { [weak self] _, response, error in
            DispatchQueue.main.async {
                guard let self = self else { return }
                if error == nil, response is HTTPURLResponse {
                    self.load(preset)
                } else {
                    self.load(localConsoleURL())
                }
            }
        }.resume()
    }

    func windowWillClose(_ notification: Notification) {
        webView.configuration.userContentController.removeScriptMessageHandler(forName: "drag")
        controllers.removeAll { $0 === self }
    }

    // MARK: 拖动带消息（dragScript 注入，见文件头；DragBroker 中转）

    func didReceiveDragMessage(_ message: WKScriptMessage) {
        let body = message.body as? NSDictionary
        let kind = body?["kind"] as? String ?? "drag"
        switch kind {
        case "drag", "dblclick":
            handleDragMessage(kind)
        case "bg":
            applyBandColor(body)
        default:
            break
        }
    }

    /// 页面报来的顶部底色 → 顶部留白带（跟页面同色；全透明就回到玻璃）。
    /// 消息形如 {kind:'bg', r,g,b,a, r2,g2,b2,a2, x}：第一段/第二段颜色 + 分界。
    private func applyBandColor(_ body: NSDictionary?) {
        guard let band = dragBand else { return }
        func component(_ key: String) -> CGFloat {
            CGFloat((body?[key] as? NSNumber)?.doubleValue ?? 0) / 255.0
        }
        func alpha(_ key: String) -> CGFloat {
            CGFloat((body?[key] as? NSNumber)?.doubleValue ?? 0)
        }
        let a1 = alpha("a"), a2 = alpha("a2")
        guard a1 > 0 else {
            band.bandColor = nil
            band.bandColor2 = nil
            band.bandSplit = 1
            shellDebug("drag band color: none（保持玻璃/主题色）")
            return
        }
        band.bandColor = NSColor(srgbRed: component("r"), green: component("g"),
                                 blue: component("b"), alpha: a1)
        band.bandColor2 = a2 > 0
            ? NSColor(srgbRed: component("r2"), green: component("g2"), blue: component("b2"), alpha: a2)
            : nil
        band.bandSplit = CGFloat((body?["x"] as? NSNumber)?.doubleValue ?? 1)
        shellDebug(String(format: "drag band color: rgba(%d, %d, %d, %.2f) | rgba(%d, %d, %d, %.2f) split %.3f",
                          Int(component("r") * 255 + 0.5), Int(component("g") * 255 + 0.5),
                          Int(component("b") * 255 + 0.5), a1,
                          Int(component("r2") * 255 + 0.5), Int(component("g2") * 255 + 0.5),
                          Int(component("b2") * 255 + 0.5), a2, band.bandSplit))
    }

    private func handleDragMessage(_ kind: String) {
        guard let win = window else { return }
        if kind == "dblclick" {
            // 页面顶部那 40px 的双击：跟顶部留白带同一套动作（performTitlebarDoubleClick）。
            performTitlebarDoubleClick(on: win)
            return
        }
        if let event = NSApplication.shared.currentEvent,
           event.type == .leftMouseDown || event.type == .leftMouseDragged {
            win.performDrag(with: event)
            return
        }
        // 现场事件没赶上（mousemove 晚于 message 的常态路径）：合成一个
        // 带按下状态的 dragged 事件给 performDrag，它会接管跟踪到松开为止。
        let point = NSEvent.mouseLocation
        if let event = NSEvent.mouseEvent(with: .leftMouseDragged,
                                          location: point,
                                          modifierFlags: NSEvent.ModifierFlags(rawValue: 1), // leftMouseButton
                                          timestamp: 0,
                                          windowNumber: win.windowNumber,
                                          context: nil,
                                          eventNumber: 0,
                                          clickCount: 1,
                                          pressure: 1) {
            win.performDrag(with: event)
        }
    }

    // 后端可能还没起来：加载失败就 1 秒后重试（同一个地址），最多 30 次。
    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        retry()
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        retry()
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        retries = 0
    }

    private func retry() {
        guard retries < 30 else { return }
        retries += 1
        DispatchQueue.main.asyncAfter(deadline: .now() + 1.0) { [weak self] in
            guard let self = self else { return }
            self.load(self.currentURL)
        }
    }

    // window.open / target=_blank：内部地址（本机 / shell.url 的站）开独立窗口；
    // 外部链接交给默认浏览器。
    func webView(_ webView: WKWebView,
                 createWebViewWith configuration: WKWebViewConfiguration,
                 for navigationAction: WKNavigationAction,
                 windowFeatures: WKWindowFeatures) -> WKWebView? {
        guard let url = navigationAction.request.url else { return nil }
        if isInternalURL(url) {
            let controller = MainWindowController(initialURL: url)
            controllers.append(controller)
            controller.showWindow(nil)
            return controller.webView
        }
        NSWorkspace.shared.open(url)
        return nil
    }

    // 顶层导航到外部地址：交给默认浏览器，外壳只服务自己那个站。
    func webView(_ webView: WKWebView,
                 decidePolicyFor navigationAction: WKNavigationAction,
                 decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        if let url = navigationAction.request.url,
           navigationAction.targetFrame?.isMainFrame == true,
           let scheme = url.scheme, scheme == "http" || scheme == "https",
           !isInternalURL(url) {
            NSWorkspace.shared.open(url)
            decisionHandler(.cancel)
            return
        }
        decisionHandler(.allow)
    }
}

final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationDidFinishLaunching(_ notification: Notification) {
        buildMenu()
        let controller = MainWindowController()
        controllers.append(controller)
        controller.showWindow(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool {
        true
    }

    @objc private func reloadActive() { activeWebView()?.reload() }
    @objc private func zoomIn() { activeWebView()?.pageZoom += 0.1 }
    @objc private func zoomOut() { activeWebView()?.pageZoom = max(0.5, (activeWebView()?.pageZoom ?? 1) - 0.1) }
    @objc private func zoomReset() { activeWebView()?.pageZoom = 1 }

    private func activeWebView() -> WKWebView? {
        NSApp.keyWindow?.contentView as? WKWebView
    }

    private func buildMenu() {
        let main = NSMenu()

        let appItem = NSMenuItem()
        main.addItem(appItem)
        let appMenu = NSMenu()
        appMenu.addItem(withTitle: "关于 \(kAppName)", action: #selector(NSApplication.orderFrontStandardAboutPanel(_:)), keyEquivalent: "")
        appMenu.addItem(.separator())
        appMenu.addItem(withTitle: "隐藏 \(kAppName)", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        appMenu.addItem(.separator())
        appMenu.addItem(withTitle: "退出 \(kAppName)", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        appItem.submenu = appMenu

        let editItem = NSMenuItem()
        main.addItem(editItem)
        let editMenu = NSMenu(title: "编辑")
        editMenu.addItem(withTitle: "撤销", action: Selector(("undo:")), keyEquivalent: "z")
        editMenu.addItem(withTitle: "重做", action: Selector(("redo:")), keyEquivalent: "Z")
        editMenu.addItem(.separator())
        editMenu.addItem(withTitle: "剪切", action: #selector(NSText.cut(_:)), keyEquivalent: "x")
        editMenu.addItem(withTitle: "拷贝", action: #selector(NSText.copy(_:)), keyEquivalent: "c")
        editMenu.addItem(withTitle: "粘贴", action: #selector(NSText.paste(_:)), keyEquivalent: "v")
        editMenu.addItem(withTitle: "全选", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        editItem.submenu = editMenu

        let viewItem = NSMenuItem()
        main.addItem(viewItem)
        let viewMenu = NSMenu(title: "显示")
        func add(_ menu: NSMenu, _ title: String, _ action: Selector, _ key: String) {
            let item = NSMenuItem(title: title, action: action, keyEquivalent: key)
            item.target = self
            menu.addItem(item)
        }
        add(viewMenu, "重新加载", #selector(reloadActive), "r")
        viewMenu.addItem(.separator())
        add(viewMenu, "放大", #selector(zoomIn), "=")
        add(viewMenu, "缩小", #selector(zoomOut), "-")
        add(viewMenu, "实际大小", #selector(zoomReset), "0")
        viewItem.submenu = viewMenu

        let windowItem = NSMenuItem()
        main.addItem(windowItem)
        let windowMenu = NSMenu(title: "窗口")
        windowMenu.addItem(withTitle: "最小化", action: #selector(NSWindow.performMiniaturize(_:)), keyEquivalent: "m")
        windowMenu.addItem(withTitle: "关闭", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        windowItem.submenu = windowMenu

        NSApp.mainMenu = main
        NSApp.windowsMenu = windowMenu
    }
}

let app = NSApplication.shared
let delegate = AppDelegate()
app.delegate = delegate
app.setActivationPolicy(.regular)
app.run()
