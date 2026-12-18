// Shell.swift — woohkit 通用 macOS 极简外壳：一个只打开本机服务的窗口。
//
// 用 WKWebView(系统自带 WebKit)而不是 Chrome:进程属于自己,程序坞/切换器
// 里显示的就是本应用图标，窗口没有浏览器工具栏。端口每次启动时从用户目录
// 下的 <PortRelPath> 读取，读不到退回 DefaultPort；要打开的地址则是隔壁的
// <UrlRelPath>（「只装壳」的安装脚本写的，见 runtimeAppURL），它优先于构建时
// 预设的 kAppUrl。
//
// 外观两个开关（kGlass / kFrameless，来自项目 alive/woohkit.json 的 shell 块）：
//   - kGlass：整窗一块透明玻璃——NSVisualEffectView(.hudWindow, behindWindow)
//     当底，WKWebView 透明叠在上面（做法照搬 Zen Browser 的 macOS 实现
//     ZenWindowMaterialView）。页面自己用半透明背景（rgba/transparent）就能
//     透出玻璃；页面不透明时玻璃只在标题栏/露出处显形。
//   - kFrameless：隐藏标题栏只剩红绿灯。页面直接铺满整个窗口（没有顶部留白带，
//     视觉上只有页面自己）；拖动靠注入的 dragScript：在窗口顶部 shell.dragHeight
//     像素内，落在非交互、不可选文字处按住挪 = 原生 performDrag 拖窗，双击 =
//     系统设置里「双击标题栏」的动作（默认最大化/还原）；按钮/链接/输入框、
//     cursor 非默认处、可选中的文字都留给页面自己。dragHeight = 0 不启用拖动区。
//     红绿灯是系统画的、浮在页面之上（占住的左上角点不到页面）。
//     fullSizeContentView 的隐形标题栏那段本来拖不动（WKWebView 把鼠标事件全吃了），
//     dragScript 顺带补上这一段。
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

/// 双击「标题栏」（顶部拖动区）时执行的动作：跟随系统设置「双击窗口标题栏时」
/// ——最大化（默认）/ 最小化 / 无动作。macOS 上「最大化」= performZoom
/// （跟绿色按钮一样填满可视区、不进全屏）。页面顶部拖动区里的双击
/// （dragScript）也走这里。
func performTitlebarDoubleClick(on window: NSWindow?) {
    guard let window = window else { return }
    switch UserDefaults.standard.string(forKey: "AppleActionOnDoubleClick") {
    case "Minimize": window.miniaturize(nil)
    case "None":     break
    default:         window.performZoom(nil)
    }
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

/// 壳要打开的地址里，运行时可写的那一份：<PortRelPath> 隔壁的 shell-url
/// （「只装壳」的安装脚本写的，写的就是当时那一页的地址）。读到就用它，读不到
/// 再去看构建时预设的 kAppUrl。
func runtimeAppURL() -> URL? {
    let file = FileManager.default.homeDirectoryForCurrentUser
        .appendingPathComponent(kUrlRelPath)
    guard let raw = try? String(contentsOf: file, encoding: .utf8) else { return nil }
    let text = raw.trimmingCharacters(in: .whitespacesAndNewlines)
    guard !text.isEmpty, let url = URL(string: text) else { return nil }
    switch url.scheme {
    case "file": return url
    case "http", "https": return url.host != nil ? url : nil
    default: return nil
    }
}

/// 这个壳认作「自己的」那个站：运行时的 shell-url 优先，其次构建时预设的
/// shell.url。本机服务不在其中（另有 isLocalURL）。
func configuredAppURL() -> URL? {
    runtimeAppURL() ?? (kAppUrl.isEmpty ? nil : URL(string: kAppUrl))
}

func isLocalURL(_ url: URL) -> Bool {
    guard let host = url.host else { return false }
    return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

/// 外壳「内部」的地址：本机，或壳认下的那个站（运行时的 shell-url / 预设的
/// shell.url，含 file:// 单页）。内部的留在窗口里；外部的交给系统浏览器。
func isInternalURL(_ url: URL) -> Bool {
    if isLocalURL(url) { return true }
    guard let preset = configuredAppURL() else { return false }
    if preset.scheme == "file" { return url.scheme == "file" }
    guard let host = url.host, let presetHost = preset.host else { return false }
    return url.scheme == preset.scheme && host == presetHost
}

// 顶部拖动区的高度（shell.dragHeight，默认 8；0 = 不启用）。页面从窗口最顶
// 开始正常渲染，这条高度只决定注入的拖动区有多高，不占页面位置。
let kDragZone = kDragHeight

// dragScript — 顶部拖动区：注入到每个主页面，netscape 没有的东西：
//   - 顶部 kDragZone 像素内按下+挪 ≥4px，且落点不是交互元素 / 可选文字 →
//     通知外壳 performDrag；
//   - 交互元素（按钮/链接/输入框/iframe/…、cursor 非默认、文字）留给页面；
//   - 双击非交互处 = 最大化/还原（照原生标题栏的双击惯例）；
//   - 页面不想要某处被拖：给元素加 class="no-drag"（或 data-no-drag）。
//   - kDragZone = 0 时不注入（调用方判断）。
let dragScript = """
(function () {
  if (window.top !== window) return;
  if (window.__dragHook) return; window.__dragHook = 1;
  var BAND = \(kDragZone), MOVE = 4;
  var IGNORE = 'button,a,input,select,textarea,option,summary,video,audio,iframe,canvas,'
    + 'label,[role=button],[role=slider],[role=tab],[role=link],[role=textbox],'
    + '[role=checkbox],[role=radio],[role=switch],[role=combobox],[role=menuitem],'
    + '[draggable=true],[contenteditable],[onclick],.no-drag,[data-no-drag],'
    + '#__woohkit_controls';
  var down = null;
  function webkit() { return window.webkit && window.webkit.messageHandlers.drag; }
  function say(kind) { var w = webkit(); if (w) w.postMessage({ kind: kind }); }
  function cursorOf(el) {
    while (el && el.nodeType === 1) {
      var c = '';
      try { c = getComputedStyle(el).cursor; } catch (e) {}
      if (c && c !== 'auto' && c !== 'default' && c !== 'inherit') return c;
      el = el.parentElement;
    }
    return '';
  }
  function onSelectableText(el, x, y) {
    var r = null;
    try {
      if (document.caretRangeFromPoint) r = document.caretRangeFromPoint(x, y);
      else if (document.caretPositionFromPoint) {
        var p = document.caretPositionFromPoint(x, y);
        if (p) r = { startContainer: p.offsetNode, startOffset: p.offset };
      }
    } catch (e) { r = null; }
    if (!r || !r.startContainer || r.startContainer.nodeType !== 3) return false;
    var tn = r.startContainer, pe = tn.parentElement;
    if (!pe || !tn.nodeValue) return false;
    try {
      var cs = getComputedStyle(pe);
      if (cs.userSelect === 'none' || cs.webkitUserSelect === 'none') return false;
    } catch (e) {}
    // caretRangeFromPoint 在空白处也会返回最近的文字位置：只有紧邻光标的那个
    // 字符矩形真的盖住落点，才算落在可选文字上。
    for (var off = Math.max(0, r.startOffset - 1); off <= Math.min(tn.length - 1, r.startOffset); off++) {
      if (off < 0 || off >= tn.length) continue;
      if (/\\s/.test(tn.nodeValue.charAt(off))) continue;
      var rg = document.createRange();
      rg.setStart(tn, off); rg.setEnd(tn, off + 1);
      var rc = rg.getBoundingClientRect();
      if (rc.width > 0 && rc.height > 0 &&
          x >= rc.left - 2 && x <= rc.right + 2 &&
          y >= rc.top - 2 && y <= rc.bottom + 2) return true;
    }
    return false;
  }
  function blocked(el, x, y) {
    if (!(el instanceof Element)) return true;
    if (el.closest(IGNORE)) return true;
    if (cursorOf(el)) return true;
    if (onSelectableText(el, x, y)) return true;
    return false;
  }
  window.addEventListener('mousedown', function (e) {
    down = null;
    if (e.button !== 0) return;
    if (e.shiftKey || e.metaKey || e.ctrlKey || e.altKey) return;
    if (e.clientY >= BAND) return;
    var t = e.target;
    if (!(t instanceof Element) || blocked(t, e.clientX, e.clientY)) return;
    down = { x: e.clientX, y: e.clientY };
    if (e.cancelable) e.preventDefault();
  }, true);
  window.addEventListener('mousemove', function (e) {
    if (!down || e.buttons === 0) return;
    var dx = e.clientX - down.x, dy = e.clientY - down.y;
    if (dx * dx + dy * dy < MOVE * MOVE) return;
    down = null;
    if (e.cancelable) e.preventDefault();
    say('drag');
  }, true);
  window.addEventListener('mouseup', function () { down = null; }, true);
  window.addEventListener('blur', function () { down = null; });
  window.addEventListener('dblclick', function (e) {
    if (e.button !== 0 || e.clientY >= BAND) return;
    var t = e.target;
    if (!(t instanceof Element) || blocked(t, e.clientX, e.clientY)) return;
    if (e.cancelable) e.preventDefault();
    say('dblclick');
  }, true);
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

    init(initialURL: URL? = nil) {
        let config = WKWebViewConfiguration()
        // kFrameless 才需要注入拖动带（见文件头）；原生标题栏模式系统本来就能拖。
        // broker 现在建（init 里局部量，userContentController 强持有它），target
        // 等 super.init 之后再补（Swift 不让 super.init 前碰 self）。
        let broker = DragBroker()
        if kFrameless && kDragHeight > 0 {
            config.userContentController.add(broker, name: "drag")
            config.userContentController.addUserScript(
                WKUserScript(source: dragScript, injectionTime: .atDocumentStart, forMainFrameOnly: true))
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

            // 无边框：页面铺满整窗、顶到窗口最上沿（没有单独的留白带，视觉上
            // 处处都是页面自己；拖动归 dragScript）；原生标题栏：页面让开标题栏
            // （safe area 就是标题栏高度），玻璃仍铺到标题栏底下。
            wv.translatesAutoresizingMaskIntoConstraints = false
            effect.addSubview(wv)
            var constraints = [
                wv.leadingAnchor.constraint(equalTo: effect.leadingAnchor),
                wv.trailingAnchor.constraint(equalTo: effect.trailingAnchor),
                wv.bottomAnchor.constraint(equalTo: effect.bottomAnchor),
            ]
            if kFrameless {
                constraints.append(wv.topAnchor.constraint(equalTo: effect.topAnchor))
            } else {
                constraints.append(wv.topAnchor.constraint(equalTo: effect.safeAreaLayoutGuide.topAnchor))
            }
            NSLayoutConstraint.activate(constraints)
            win.contentView = effect
        } else {
            // 不透明：一个主题色容器当底，加载瞬间不闪灰/白。无边框时页面同样
            // 铺满整窗（没有留白带，拖动归 dragScript）。
            win.backgroundColor = theme
            win.titlebarAppearsTransparent = true
            let container = NSView(frame: NSRect(origin: .zero, size: wv.frame.size))
            container.autoresizingMask = [.width, .height]
            container.wantsLayer = true
            container.layer?.backgroundColor = theme.cgColor
            wv.translatesAutoresizingMaskIntoConstraints = false
            container.addSubview(wv)
            let constraints = [
                wv.leadingAnchor.constraint(equalTo: container.leadingAnchor),
                wv.trailingAnchor.constraint(equalTo: container.trailingAnchor),
                wv.topAnchor.constraint(equalTo: container.topAnchor),
                wv.bottomAnchor.constraint(equalTo: container.bottomAnchor),
            ]
            NSLayoutConstraint.activate(constraints)
            win.contentView = container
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

    /// 开机决定打开哪个地址：运行时的 shell-url / 预设的 shell.url 先探一次
    /// （4 秒），通就用它，不通退回本机服务。**不能**在窗口里来回切：WKWebView
    /// 在 SSL 失败之后再 load 会卡住（实测回调都不再触发），所以这件事只在启动
    /// 时做一次。
    private func resolveStartupURL() {
        guard let preset = configuredAppURL() else {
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

    // MARK: 拖动消息（dragScript 注入，见文件头；DragBroker 中转）

    func didReceiveDragMessage(_ message: WKScriptMessage) {
        let body = message.body as? NSDictionary
        let kind = body?["kind"] as? String ?? "drag"
        switch kind {
        case "drag", "dblclick":
            handleDragMessage(kind)
        default:
            break
        }
    }

    private func handleDragMessage(_ kind: String) {
        guard let win = window else { return }
        if kind == "dblclick" {
            // 页面顶部拖动区里的双击：跟随系统「双击标题栏」设置。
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
