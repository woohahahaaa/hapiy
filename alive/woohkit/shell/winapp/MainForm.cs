// MainForm.cs — woohkit 通用 Windows 外壳：一个只打开本机控制台的窗口。
//
// 用系统自带的 WebView2 运行时（Win10/11 随 Edge 预装）而不是打包浏览器：
// 进程属于自己，任务栏/Alt-Tab 里显示的就是本应用图标，窗口没有浏览器工具栏。
// 端口每次启动时从用户目录下的 <PortRelPath> 读取，读不到退回 DefaultPort；
// 后端没起来就每秒重试，最多 30 次。
//
// 外观两个开关（ShellConfig.Glass / ShellConfig.Frameless，来自项目
// alive/woohkit.json 的 shell 块）：
//   - Frameless：无边框，页面从窗口最顶铺满整窗；右端三个浮动窗口按钮（最小化/
//     最大化/关闭，注入页面顶层的独立浮层）只占按钮自己的矩形，页面在别处照常
//     显示/可点；窗口边缘 6px 可拉伸。窗口本体仍是标准可调窗口（WM_NCCALCSIZE
//     把非客户区清掉），贴边分屏、圆角、投影都是系统原生行为。false = 系统原生
//     标题栏（深色）。
//     ShellConfig.DragHeight（shell.dragHeight）指定顶部可拖窗口区域高度：页面
//     不挪位，在顶部这段高度内、落在非交互/不可选文字处按住挪 → 系统原生拖窗，
//     双击 → 最大化/还原；按钮/链接/输入框、cursor 非默认处、可选文字都留给
//     页面；0 = 不启用拖动区。窗口按钮不受这条高度影响。
//   - Glass：Win11 22H2+（build ≥ 22621）用 DWM 系统背景材质（Acrylic）+ 扩展
//     边框，页面底色透明、DWM 材质透出来（窗体在扩展边框区用黑清底 = 透明）；
//     其它系统（Win10 等）自动退回主题色纯色，不会黑屏。页面用半透明背景
//     （rgba/transparent）就透出玻璃；不透明时盖住整窗。
//
// 本文件只写通用逻辑；应用名/端口/主题色/外观来自构建时生成的 ShellConfig.cs
// （shell/winapp/build.sh），项目不要去改这里。

using System;
using System.Diagnostics;
using System.Drawing;
using System.IO;
using System.Net.Http;
using System.Runtime.InteropServices;
using System.Threading.Tasks;
using System.Windows.Forms;
using Microsoft.Web.WebView2.Core;
using Microsoft.Web.WebView2.WinForms;

namespace KitShell
{
    internal sealed class MainForm : Form
    {
        private const int MaxRetries = 30;

        // 注入页面的脚本（均只在顶层 frame 跑）：
        //   - DragScript：顶部拖动区（ShellConfig.DragHeight > 0 时注入）；
        //   - ButtonsScript：无边框时右端三个浮动窗口按钮（页面顶层独立浮层，
        //     只占按钮矩形，页面其它地方照常可点）。
        // 消息是字符串：drag / dblclick / min / max / close。
        private static readonly string DragScript = @"
(function () {
  if (window.top !== window) return;
  if (window.__dragHook) return; window.__dragHook = 1;
  var BAND = " + ShellConfig.DragHeight + @", MOVE = 4;
  var IGNORE = 'button,a,input,select,textarea,option,summary,video,audio,iframe,canvas,'
    + 'label,[role=button],[role=slider],[role=tab],[role=link],[role=textbox],'
    + '[role=checkbox],[role=radio],[role=switch],[role=combobox],[role=menuitem],'
    + '[draggable=true],[contenteditable],[onclick],.no-drag,[data-no-drag],'
    + '#__woohkit_controls';
  var down = null;
  function post(kind) {
    try { if (window.chrome && window.chrome.webview) window.chrome.webview.postMessage(kind); } catch (e) {}
  }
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
    for (var off = Math.max(0, r.startOffset - 1); off <= Math.min(tn.length - 1, r.startOffset); off++) {
      if (off < 0 || off >= tn.length) continue;
      if (/\s/.test(tn.nodeValue.charAt(off))) continue;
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
    post('drag');
  }, true);
  window.addEventListener('mouseup', function () { down = null; }, true);
  window.addEventListener('blur', function () { down = null; });
  window.addEventListener('dblclick', function (e) {
    if (e.button !== 0 || e.clientY >= BAND) return;
    var t = e.target;
    if (!(t instanceof Element) || blocked(t, e.clientX, e.clientY)) return;
    if (e.cancelable) e.preventDefault();
    post('dblclick');
  }, true);
})();
";

        private const string ButtonsScript = @"
(function () {
  if (window.top !== window) return;
  if (window.__woohkitButtons) return; window.__woohkitButtons = 1;
  var CAPTION = 32, BTN = 46;
  function post(kind) {
    try { if (window.chrome && window.chrome.webview) window.chrome.webview.postMessage(kind); } catch (e) {}
  }
  function build() {
    if (document.getElementById('__woohkit_controls')) return;
    var host = document.createElement('div');
    host.id = '__woohkit_controls';
    host.style.cssText = 'position:fixed!important;top:0!important;right:0!important;'
      + 'width:' + (BTN * 3) + 'px!important;height:' + CAPTION + 'px!important;'
      + 'z-index:2147483647!important;pointer-events:none!important;'
      + 'margin:0!important;padding:0!important;border:0!important;background:transparent!important;';
    var root = host.attachShadow ? host.attachShadow({ mode: 'open' }) : host;
    var css = ''
      + '.wrap{position:absolute;top:0;right:0;display:flex;width:' + (BTN * 3) + 'px;height:' + CAPTION + 'px;pointer-events:none;}'
      + '.btn{position:relative;width:' + BTN + 'px;height:' + CAPTION + 'px;margin:0;padding:0;border:0;'
      + 'background:transparent;pointer-events:auto;cursor:default;outline:none;'
      + '-webkit-user-select:none;user-select:none;-webkit-app-region:no-drag;}'
      + '.btn:hover{background:rgba(128,128,128,.28);}'
      + '.btn.close:hover{background:#c42b1c;}'
      + '.glyph{position:absolute;left:50%;top:50%;display:block;'
      + 'background:rgba(235,235,235,.96);box-shadow:0 0 1px rgba(0,0,0,.75),0 0 1px rgba(255,255,255,.35);}'
      + '.min{width:10px;height:1px;transform:translate(-50%,-50%);}'
      + '.max{width:10px;height:10px;margin:-1px 0 0 -1px;background:transparent!important;'
      + 'border:1px solid rgba(235,235,235,.96);box-shadow:0 0 1px rgba(0,0,0,.75);transform:translate(-50%,-50%);}'
      + '.restore{width:9px;height:9px;margin:-1px 0 0 -1px;background:transparent!important;'
      + 'border:1px solid rgba(235,235,235,.96);box-shadow:0 0 1px rgba(0,0,0,.75);transform:translate(-50%,-50%);}'
      + '.restore::before{content:"";position:absolute;left:2px;top:-4px;width:9px;height:9px;'
      + 'border:1px solid rgba(235,235,235,.96);border-bottom:0;border-left:0;background:transparent;}'
      + '.close-x{width:11px;height:11px;background:transparent!important;box-shadow:none;transform:translate(-50%,-50%);}'
      + '.close-x::before,.close-x::after{content:"";position:absolute;left:5px;top:0;width:1px;height:11px;'
      + 'background:rgba(235,235,235,.96);box-shadow:0 0 1px rgba(0,0,0,.75);}'
      + '.close-x::before{transform:rotate(45deg);}'
      + '.close-x::after{transform:rotate(-45deg);}'
      + '.btn.close:hover .glyph{background:rgba(255,255,255,.96)!important;}'
      + '.btn.close:hover .close-x{background:transparent!important;}'
      + '.btn.close:hover .close-x::before,.btn.close:hover .close-x::after{background:rgba(255,255,255,.96);box-shadow:none;}';
    var st = document.createElement('style');
    st.textContent = css;
    root.appendChild(st);
    var wrap = document.createElement('div');
    wrap.className = 'wrap';
    function make(kind, cls) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'btn ' + cls;
      b.setAttribute('aria-label', kind);
      var g = document.createElement('span');
      g.className = 'glyph ' + (kind === 'min' ? 'min' : kind === 'close' ? 'close-x' : 'max');
      b.appendChild(g);
      b.addEventListener('mousedown', function (e) { e.stopPropagation(); });
      b.addEventListener('dblclick', function (e) { e.preventDefault(); e.stopPropagation(); });
      b.addEventListener('click', function (e) {
        e.preventDefault(); e.stopPropagation(); post(kind);
      });
      wrap.appendChild(b);
      return b;
    }
    make('min', 'minbtn');
    var maxBtn = make('max', 'maxbtn');
    make('close', 'close');
    root.appendChild(wrap);
    (document.documentElement || document.body).appendChild(host);
    window.__woohkitWinState = function (maximized) {
      var g = maxBtn.querySelector('.glyph');
      if (g) g.className = 'glyph ' + (maximized ? 'restore' : 'max');
    };
  }
  if (document.documentElement) build();
  else document.addEventListener('DOMContentLoaded', build);
})();
";

        // 与界面主题色一致（由构建时生成的 ShellConfig 决定）。
        private static readonly Color ThemeColor = Color.FromArgb(ShellConfig.ThemeR, ShellConfig.ThemeG, ShellConfig.ThemeB);

        [DllImport("dwmapi.dll")]
        private static extern int DwmSetWindowAttribute(IntPtr hwnd, int attr, ref int value, int size);

        [StructLayout(LayoutKind.Sequential)]
        private struct MARGINS { public int left, top, right, bottom; }

        [DllImport("dwmapi.dll")]
        private static extern int DwmExtendFrameIntoClientArea(IntPtr hwnd, ref MARGINS margins);

        [StructLayout(LayoutKind.Sequential)]
        private struct RECT { public int left, top, right, bottom; }

        [StructLayout(LayoutKind.Sequential)]
        private struct NCCALCSIZE_PARAMS
        {
            public RECT rgrc0, rgrc1, rgrc2;
            public IntPtr lppos;
        }

        [StructLayout(LayoutKind.Sequential)]
        private struct MONITORINFO
        {
            public int cbSize;
            public RECT rcMonitor, rcWork;
            public uint dwFlags;
        }

        [DllImport("user32.dll")]
        private static extern IntPtr MonitorFromWindow(IntPtr hwnd, int flags);

        [DllImport("user32.dll")]
        private static extern bool GetMonitorInfo(IntPtr hMonitor, ref MONITORINFO lpmi);

        [DllImport("user32.dll")]
        private static extern bool IsZoomed(IntPtr hwnd);

        [DllImport("user32.dll")]
        private static extern bool ReleaseCapture();

        [DllImport("user32.dll")]
        private static extern IntPtr SendMessage(IntPtr hwnd, int msg, IntPtr wParam, IntPtr lParam);

        private static void ApplyDarkTitlebar(Form form)
        {
            // DWMWA_USE_IMMERSIVE_DARK_MODE：20 是 Win10 2004+/Win11 的官方值，
            // 19 是 Win10 1903-2004 的旧值；不支持的系统两个都会失败，忽略即可。
            int on = 1;
            if (DwmSetWindowAttribute(form.Handle, 20, ref on, 4) != 0)
            {
                DwmSetWindowAttribute(form.Handle, 19, ref on, 4);
            }
        }

        private static int WindowsBuild()
        {
            try
            {
                using (var key = Microsoft.Win32.Registry.LocalMachine.OpenSubKey(
                           @"SOFTWARE\Microsoft\Windows NT\CurrentVersion"))
                {
                    int build;
                    if (key != null &&
                        int.TryParse(Convert.ToString(key.GetValue("CurrentBuildNumber")), out build))
                    {
                        return build;
                    }
                }
            }
            catch
            {
                // 读不到就当作老系统：不上毛玻璃
            }
            return 0;
        }

        private static int _openForms;

        private readonly WebView2 _view = new WebView2();
        private readonly Timer _retryTimer = new Timer();
        private readonly string _initialUrl;
        private int _retries;

        // 无边框模式的度量与状态（Frameless 关掉时都为 0）。
        private readonly int _captionH;
        private readonly int _btnW;
        private readonly int _resizeB;
        private bool _backdropOk;

        public MainForm(string initialUrl = null)
        {
            _initialUrl = initialUrl;

            if (ShellConfig.Frameless)
            {
                _captionH = (int)Math.Round(32.0 * DeviceDpi / 96.0);
                _btnW = (int)Math.Round(46.0 * DeviceDpi / 96.0);
                _resizeB = (int)Math.Round(6.0 * DeviceDpi / 96.0);
            }

            Text = ShellConfig.AppName;
            ClientSize = new Size(1380, 880);
            MinimumSize = new Size(720, 480);
            StartPosition = FormStartPosition.CenterScreen;
            try { Icon = Icon.ExtractAssociatedIcon(Application.ExecutablePath); } catch { }

            // 主题色：没上玻璃（老系统 / glass=false）时是窗口底色；上了玻璃
            // 时只在没有系统材质的机器上显形（标题条底色），有材质时不刷背景。
            BackColor = ThemeColor;
            if (ShellConfig.Frameless)
            {
                // 保留“标准可调窗口”本体（原生拉伸/分屏/最大化/圆角投影），
                // 非客户区由 WM_NCCALCSIZE 画没（见 WndProc）；页面铺满整窗。
                DoubleBuffered = true;
                ResizeRedraw = true;
            }
            else
            {
                // 原生标题栏走系统深色模式，需要窗口句柄，在 Shown 里再调一次。
                Shown += (s, e) => ApplyDarkTitlebar(this);
            }

            _view.Dock = DockStyle.Fill;
            _view.DefaultBackgroundColor = ThemeColor;
            Controls.Add(_view);

            _retryTimer.Interval = 1000;
            _retryTimer.Tick += (s, e) => { _retryTimer.Stop(); Navigate(_currentUrl); };

            Load += async (s, e) => await InitAsync();
            FormClosed += (s, e) => { if (--_openForms <= 0) Application.Exit(); };
            _openForms++;
        }

        protected override void OnHandleCreated(EventArgs e)
        {
            base.OnHandleCreated(e);
            if (!ShellConfig.Glass) return;

            // Win11 22H2+ 才有系统背景材质；不支持就退回主题色纯色。
            if (WindowsBuild() >= 22621)
            {
                int on = 1;
                DwmSetWindowAttribute(Handle, 20, ref on, 4);       // 深色模式
                int round = 2;
                DwmSetWindowAttribute(Handle, 33, ref round, 4);    // Win11 圆角
                int acrylic = 3;                                    // DWMWA_SYSTEMBACKDROP_TYPE
                if (DwmSetWindowAttribute(Handle, 38, ref acrylic, 4) == 0)
                {
                    var m = new MARGINS { left = -1, top = -1, right = -1, bottom = -1 };
                    DwmExtendFrameIntoClientArea(Handle, ref m);
                    _backdropOk = true;
                    // 窗体自己不再刷背景，DWM 的材质才透得出来；标题条每次
                    // OnPaint 用黑色清底（扩展边框区里黑=透明）。
                    SetStyle(ControlStyles.Opaque | ControlStyles.AllPaintingInWmPaint, true);
                    Invalidate();
                }
            }
        }

        private static Point LParamPoint(IntPtr lParam)
        {
            int v = lParam.ToInt32();
            return new Point(unchecked((short)(v & 0xFFFF)), unchecked((short)((v >> 16) & 0xFFFF)));
        }

        protected override void WndProc(ref Message m)
        {
            const int WM_NCCALCSIZE = 0x0083, WM_NCHITTEST = 0x0084, WM_NCLBUTTONDBLCLK = 0x00A3;

            if (ShellConfig.Frameless)
            {
                if (m.Msg == WM_NCCALCSIZE && m.WParam != IntPtr.Zero)
                {
                    // 客户区 = 整个窗口：系统标题栏与边框就“画没”了，窗口在系统
                    // 眼里仍是个标准可调窗口（分屏/最大化/圆角投影都还在）。
                    if (IsZoomed(Handle))
                    {
                        // 最大化时窗口比工作区大出边框厚度，客户区按工作区收一下，
                        // 否则底部/右侧会有几个像素被裁掉。
                        var p = (NCCALCSIZE_PARAMS)Marshal.PtrToStructure(m.LParam, typeof(NCCALCSIZE_PARAMS));
                        var monitor = MonitorFromWindow(Handle, 2);    // MONITOR_DEFAULTTONEAREST
                        var mi = new MONITORINFO();
                        mi.cbSize = Marshal.SizeOf(typeof(MONITORINFO));
                        if (GetMonitorInfo(monitor, ref mi))
                        {
                            p.rgrc0 = mi.rcWork;
                            Marshal.StructureToPtr(p, m.LParam, false);
                        }
                    }
                    m.Result = IntPtr.Zero;
                    return;
                }
                if (m.Msg == WM_NCHITTEST)
                {
                    var pt = PointToClient(LParamPoint(m.LParam));
                    // 右端三个浮动窗口按钮（页面里的浮层）：即使贴着窗口上沿/右沿，
                    // 也把鼠标交给页面点按钮，不让系统当成拉伸边框。
                    if (InCaptionButtons(pt))
                    {
                        m.Result = (IntPtr)1;    // HTCLIENT
                        return;
                    }
                    base.WndProc(ref m);
                    if (m.Result.ToInt32() == 1)    // HTCLIENT
                    {
                        m.Result = (IntPtr)RefineHitTest(pt);
                    }
                    return;
                }
                if (m.Msg == WM_NCLBUTTONDBLCLK && m.WParam.ToInt32() == 2)    // HTCAPTION
                {
                    ToggleMaximize();
                    return;
                }
            }
            base.WndProc(ref m);
        }

        // 右端三个窗口按钮的矩形（页面浮层占的地方；物理像素）。
        private bool InCaptionButtons(Point p)
        {
            return ShellConfig.Frameless && _captionH > 0 &&
                   p.X >= ClientSize.Width - 3 * _btnW && p.X < ClientSize.Width &&
                   p.Y >= 0 && p.Y < _captionH;
        }

        private int RefineHitTest(Point p)
        {
            const int HTCLIENT = 1;
            const int HTLEFT = 10, HTRIGHT = 11, HTTOP = 12, HTTOPLEFT = 13, HTTOPRIGHT = 14;
            const int HTBOTTOM = 15, HTBOTTOMLEFT = 16, HTBOTTOMRIGHT = 17;

            if (InCaptionButtons(p)) return HTCLIENT;

            if (WindowState == FormWindowState.Normal)
            {
                bool left = p.X < _resizeB, right = p.X >= ClientSize.Width - _resizeB;
                bool top = p.Y < _resizeB, bottom = p.Y >= ClientSize.Height - _resizeB;
                if (top && left) return HTTOPLEFT;
                if (top && right) return HTTOPRIGHT;
                if (bottom && left) return HTBOTTOMLEFT;
                if (bottom && right) return HTBOTTOMRIGHT;
                if (left) return HTLEFT;
                if (right) return HTRIGHT;
                if (top) return HTTOP;
                if (bottom) return HTBOTTOM;
            }
            return HTCLIENT;
        }

        private void ToggleMaximize()
        {
            WindowState = WindowState == FormWindowState.Maximized
                ? FormWindowState.Normal
                : FormWindowState.Maximized;
        }

        private void BeginWindowDrag()
        {
            if (!ShellConfig.Frameless || !IsHandleCreated) return;
            ReleaseCapture();
            // 让系统走原生标题栏拖动循环（最大化时系统自己会先还原再拖）。
            SendMessage(Handle, 0x00A1 /* WM_NCLBUTTONDOWN */, (IntPtr)2 /* HTCAPTION */, IntPtr.Zero);
        }

        protected override void OnPaint(PaintEventArgs e)
        {
            base.OnPaint(e);
            if (_backdropOk)
            {
                // 扩展边框区里黑色 = 全透明：整窗清黑，页面半透明处才透出 DWM 材质
                // （页面不透明时由 WebView2 整块盖住）；原生标题栏 + 玻璃同理。
                using (var b = new SolidBrush(Color.Black))
                {
                    e.Graphics.FillRectangle(b, ClientRectangle);
                }
            }
        }

        protected override void OnResize(EventArgs e)
        {
            base.OnResize(e);
            if (ShellConfig.Frameless || _backdropOk) Invalidate();
            UpdateWindowButtonsState();
        }

        private void UpdateWindowButtonsState()
        {
            try
            {
                var core = _view.CoreWebView2;
                if (!ShellConfig.Frameless || core == null) return;
                bool max = WindowState == FormWindowState.Maximized;
                core.ExecuteScriptAsync(
                    "window.__woohkitWinState&&window.__woohkitWinState(" + (max ? "true" : "false") + ")");
            }
            catch
            {
                // 页面还没就绪：下一次导航/窗口变化再同步。
            }
        }

        private static string LocalConsoleUrl()
        {
            var port = ShellConfig.DefaultPort;
            try
            {
                var path = Path.Combine(
                    Environment.GetFolderPath(Environment.SpecialFolder.UserProfile),
                    ShellConfig.PortRelPath);
                int parsed;
                if (int.TryParse(File.ReadAllText(path).Trim(), out parsed) && parsed > 0 && parsed < 65536)
                {
                    port = parsed;
                }
            }
            catch
            {
                // 没有 port 文件就退回默认端口
            }
            return "http://127.0.0.1:" + port + "/";
        }

        // 壳要打开的地址里，运行时可写的那一份：PortRelPath 隔壁的 shell-url
        // （「只装壳」的安装脚本写的，写的就是当时那一页的地址）。读到就用它，
        // 读不到再去看构建时预设的 ShellConfig.AppUrl。
        private static string RuntimeAppUrl()
        {
            try
            {
                var path = Path.Combine(
                    Environment.GetFolderPath(Environment.SpecialFolder.UserProfile),
                    ShellConfig.UrlRelPath);
                var text = File.ReadAllText(path).Trim();
                if (text.StartsWith("file:", StringComparison.OrdinalIgnoreCase))
                {
                    return text;
                }
                var uri = new Uri(text, UriKind.Absolute);
                if ((uri.Scheme == "http" || uri.Scheme == "https") && uri.Host.Length > 0)
                {
                    return text;
                }
            }
            catch
            {
                // 没有 shell-url 文件，或里面的东西不成地址：退回预设。
            }
            return null;
        }

        // 这个壳认作「自己的」那个站：运行时的 shell-url 优先，其次构建时预设的
        // shell.url。本机服务不在其中（另有 IsLocal）。
        private static string ConfiguredAppUrl()
        {
            var runtime = RuntimeAppUrl();
            if (!string.IsNullOrEmpty(runtime)) return runtime;
            return string.IsNullOrEmpty(ShellConfig.AppUrl) ? null : ShellConfig.AppUrl;
        }

        // 外壳打开的地址：运行时的 shell-url / 预设的 shell.url 优先；开机探一次，
        // 不通退回本机服务。（不来回切：WebView2 对 cert/网络错误的处理方式因版本
        // 而异，启动时定一次最稳。）
        private string _currentUrl;

        private void OpenUrl(string url)
        {
            _currentUrl = url;
            Navigate(url);
        }

        private async void ResolveStartupUrl()
        {
            var target = ConfiguredAppUrl();
            if (string.IsNullOrEmpty(target))
            {
                OpenUrl(LocalConsoleUrl());
                return;
            }
            if (target.StartsWith("file:", StringComparison.OrdinalIgnoreCase))
            {
                OpenUrl(target);
                return;
            }
            try
            {
                using (var http = new HttpClient { Timeout = TimeSpan.FromSeconds(4) })
                {
                    await http.GetAsync(target);
                }
                OpenUrl(target);
            }
            catch
            {
                OpenUrl(LocalConsoleUrl());
            }
        }

        private static bool IsLocal(Uri uri)
        {
            return uri.Host == "127.0.0.1" || uri.Host == "localhost" || uri.Host == "::1";
        }

        // 外壳「内部」的地址：本机，或壳认下的那个站（运行时的 shell-url / 预设的
        // shell.url，含 file:// 单页）。内部的留在窗口里；外部的交给系统浏览器。
        private static bool IsInternal(Uri uri)
        {
            if (IsLocal(uri)) return true;
            Uri preset;
            var target = ConfiguredAppUrl();
            if (string.IsNullOrEmpty(target) ||
                !Uri.TryCreate(target, UriKind.Absolute, out preset))
            {
                return false;
            }
            if (preset.Scheme == "file") return uri.Scheme == "file";
            return uri.Scheme == preset.Scheme && uri.Host == preset.Host;
        }

        private static void OpenInDefaultBrowser(string url)
        {
            try { Process.Start(new ProcessStartInfo(url) { UseShellExecute = true }); } catch { }
        }

        private async Task InitAsync()
        {
            try
            {
                var userData = Path.Combine(
                    Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData),
                    ShellConfig.AppName, "webview2");
                var environment = await CoreWebView2Environment.CreateAsync(null, userData, null);
                await _view.EnsureCoreWebView2Async(environment);
            }
            catch (Exception ex)
            {
                MessageBox.Show(
                    "WebView2 初始化失败：\n" + ex.Message +
                    "\n\n请确认已安装 Microsoft Edge WebView2 Runtime（Win10/11 一般随 Edge 自带）。",
                    ShellConfig.AppName, MessageBoxButtons.OK, MessageBoxIcon.Error);
                return;
            }

            // 页面底色：玻璃上了就透明，让 DWM 材质透出来；否则用主题色不闪白。
            _view.DefaultBackgroundColor = _backdropOk ? Color.Transparent : ThemeColor;

            var core = _view.CoreWebView2;

            // 无边框：页铺满整窗，窗口按钮/顶部拖动区由注入脚本负责，结果经
            // WebMessage 报回外壳。
            if (ShellConfig.Frameless)
            {
                core.WebMessageReceived += (s, e) =>
                {
                    string msg = null;
                    try { msg = e.TryGetWebMessageAsString(); } catch { }
                    if (string.IsNullOrEmpty(msg)) return;
                    switch (msg)
                    {
                        case "drag": BeginWindowDrag(); break;
                        case "dblclick": ToggleMaximize(); break;
                        case "min": WindowState = FormWindowState.Minimized; break;
                        case "max": ToggleMaximize(); break;
                        case "close": Close(); break;
                    }
                };
                try { await core.AddScriptToExecuteOnDocumentCreatedAsync(ButtonsScript); } catch { }
                if (ShellConfig.DragHeight > 0)
                {
                    try { await core.AddScriptToExecuteOnDocumentCreatedAsync(DragScript); } catch { }
                }
            }

            // window.open / target=_blank：本机页面开新窗口，外部链接交给默认浏览器。
            core.NewWindowRequested += (s, e) =>
            {
                e.Handled = true;
                Uri uri;
                if (!Uri.TryCreate(e.Uri, UriKind.Absolute, out uri)) return;
                if (IsInternal(uri)) new MainForm(uri.ToString()).Show();
                else OpenInDefaultBrowser(e.Uri);
            };

            // 顶层导航到外部地址：也交给默认浏览器，外壳只服务本机控制台。
            core.NavigationStarting += (s, e) =>
            {
                Uri uri;
                if (Uri.TryCreate(e.Uri, UriKind.Absolute, out uri) &&
                    (uri.Scheme == "http" || uri.Scheme == "https") && !IsInternal(uri))
                {
                    e.Cancel = true;
                    OpenInDefaultBrowser(e.Uri);
                }
            };

            // 后端可能还没起来：加载失败就 1 秒后重试。
            core.NavigationCompleted += (s, e) =>
            {
                if (e.IsSuccess) { _retries = 0; }
                else Retry();
                UpdateWindowButtonsState();
            };

            if (string.IsNullOrEmpty(_initialUrl)) ResolveStartupUrl();
            else OpenUrl(_initialUrl);
        }

        private void Navigate(string url)
        {
            try { _view.Source = new Uri(url); } catch { }
        }

        private void Retry()
        {
            if (_retries >= MaxRetries) return;
            _retries++;
            _retryTimer.Start();
        }
    }
}
