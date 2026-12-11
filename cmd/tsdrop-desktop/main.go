package main

import (
	"bytes"
	"context"
	_ "embed"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"tsdrop/internal/config"
	"tsdrop/internal/events"
	"tsdrop/internal/peerapi"
	"tsdrop/internal/sender"
	"tsdrop/internal/tsclient"
	"tsdrop/internal/updater"
)

//go:embed icon.png
var appIconPNG []byte

//go:embed icon-tray.png
var trayIconPNG []byte

var version = "0.6.1"

const (
	paneChat     = "chat"
	paneTools    = "tools"
	paneSettings = "settings"
)

// Brand palette derived from the tsdrop pigeon icon:
// warm taupe brown (#A6896F / #8B6D54), coral red corner (#E85D4A), warm cream (#FAF7F2).
type brandPalette struct {
	primary     ui.Color // main accent (send button, out bubbles, active borders)
	primaryDark ui.Color // hover/pressed accent
	primaryText ui.Color // text/icon on primary
	soft        ui.Color // subtle warm tint for active peer / hover
	coral       ui.Color // unread badge & danger accent
	sidebarBg   ui.Color
	mainBg      ui.Color
	cardBg      ui.Color
	border      ui.Color
	text        ui.Color
	muted       ui.Color
}

func paletteFor(dark bool) brandPalette {
	if dark {
		return brandPalette{
			primary:     ui.Hex("#A6896F"),
			primaryDark: ui.Hex("#B89B82"),
			primaryText: ui.Hex("#1A1614"),
			soft:        ui.Hex("#2A2420"),
			coral:       ui.Hex("#E85D4A"),
			sidebarBg:   ui.Hex("#1B1816"),
			mainBg:      ui.Hex("#141210"),
			cardBg:      ui.Hex("#231F1C"),
			border:      ui.Hex("#332D28"),
			text:        ui.Hex("#F2ECE6"),
			muted:       ui.Hex("#9E9287"),
		}
	}
	return brandPalette{
		primary:     ui.Hex("#8B6D54"),
		primaryDark: ui.Hex("#755A44"),
		primaryText: ui.Hex("#FFFFFF"),
		soft:        ui.Hex("#F3ECE4"),
		coral:       ui.Hex("#E85D4A"),
		sidebarBg:   ui.Hex("#FAF7F2"),
		mainBg:      ui.Hex("#FFFFFF"),
		cardBg:      ui.Hex("#F8F4EF"),
		border:      ui.Hex("#E8DFD5"),
		text:        ui.Hex("#2D241E"),
		muted:       ui.Hex("#8A7B6E"),
	}
}

type peerItem struct {
	tsclient.Peer
	Ready bool
}

type pingState struct {
	Loading  bool
	Done     bool
	Latency  time.Duration
	Direct   bool
	Relay    string
	Endpoint string
	Err      string
}

type localFileSrv struct {
	srv *http.Server
	dir string
}

type transferState struct {
	ID       string
	Peer     string
	FileName string
	Sent     int64
	Total    int64
}

// pendingAttachment is a pasted image or chosen/dropped file staged in the composer.
type pendingAttachment struct {
	ID      string
	Name    string
	Path    string     // non-empty for local files
	Data    []byte     // non-empty for clipboard images
	Size    int64
	IsImage bool
	Thumb   *ui.Bitmap // decoded thumbnail for image previews
}

type desktopApp struct {
	inbox   string
	port    int
	allow   string
	maxSize int64

	ts        tsclient.Client
	peerSrv   *peerapi.Server
	store     *peerapi.Store
	evLog     *events.Log
	stopWatch context.CancelFunc
	snd       *sender.Client
	ctx       context.Context
	cancel    context.CancelFunc

	// UI state (main thread only)
	win              *mygo.Window
	tray             *mygo.Tray
	msgHandle        ui.Handle
	timelineScroll   ui.ScrollState
	needScrollBottom bool
	logoBitmap       *ui.Bitmap
	quitting         bool
	activePane       string
	toolsTab         int
	showPeerDetail   bool
	detailLoading    bool
	peerDetails      map[string]tsclient.PeerDetail
	sshUsers         map[string]string
	netcheckRunning  bool
	netcheckErr      string
	netcheckReport   *tsclient.NetcheckReport
	serveBusy        bool
	serveUseHTTPS    bool
	serveErr         string
	serveTarget      string
	servePort        string
	serveEntries     []tsclient.ServeEntry
	localServeMu     sync.Mutex
	localServers     map[string]localFileSrv
	onlineCollapsed  bool
	offlineCollapsed bool
	self             tsclient.Peer
	tsErr            string
	peers            []peerItem
	pingResults      map[string]pingState
	pingingAll       bool
	selected         string
	history          []events.Event
	unread           map[string]int
	transfers        []*transferState
	attachments      []*pendingAttachment
	draft            string
	statusText       string
	sending          bool
	refreshing       bool
	checkingUpdate   bool
	updating         bool
	updateProgress   float64
	availableUpdate  *updater.Release
}

func defaultInbox() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "tsdrop-inbox"
	}
	if runtime.GOOS == "linux" {
		return filepath.Join(home, "tsdrop-inbox")
	}
	return filepath.Join(home, "Downloads", "tsdrop")
}

func main() {
	updater.CleanupOld()
	inboxFlag := flag.String("inbox", "", "directory to save received files and messages")
	portFlag := flag.Int("port", peerapi.DefaultPort, "TCP port to listen on Tailscale IPs")
	allowFlag := flag.String("allow", "", "comma-separated allowlist of peer names, tags, logins, or IPs")
	flag.Parse()

	savedCfg, _ := config.Load()
	chosenInbox := *inboxFlag
	if chosenInbox == "" {
		if savedCfg.Inbox != "" {
			chosenInbox = savedCfg.Inbox
		} else {
			chosenInbox = defaultInbox()
		}
	}
	sshUsers := savedCfg.SSHUsers
	if sshUsers == nil {
		sshUsers = map[string]string{}
	}
	absInbox, err := filepath.Abs(chosenInbox)
	if err != nil {
		log.Fatal(err)
	}
	st, err := peerapi.NewStore(absInbox, 20<<30)
	if err != nil {
		log.Fatalf("init inbox %s: %v", absInbox, err)
	}
	evLog, err := events.Open(absInbox)
	if err != nil {
		log.Fatalf("init event log: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	logoBmp, _ := ui.DecodeBitmapScaled(appIconPNG, 64)
	app := &desktopApp{
		inbox:            absInbox,
		port:             *portFlag,
		allow:            *allowFlag,
		maxSize:          20 << 30,
		store:            st,
		evLog:            evLog,
		snd:              sender.New(*portFlag),
		ctx:              ctx,
		cancel:           cancel,
		logoBitmap:       logoBmp,
		activePane:       paneChat,
		peerDetails:      map[string]tsclient.PeerDetail{},
		sshUsers:         sshUsers,
		localServers:     map[string]localFileSrv{},
		needScrollBottom: true,
		offlineCollapsed: true,
		pingResults:      map[string]pingState{},
		unread:           map[string]int{},
		statusText:       "正在连接本机 Tailscale…",
	}

	if items, err := evLog.Recent("", 300); err == nil {
		app.history = items
	}

	ts, err := tsclient.NewCLI()
	if err != nil {
		app.tsErr = err.Error()
		app.statusText = "未找到 Tailscale：" + err.Error()
	} else {
		app.ts = ts
		app.peerSrv = &peerapi.Server{
			TS:      ts,
			Store:   st,
			Events:  evLog,
			Allow:   peerapi.ParseAllowList(*allowFlag),
			Version: version,
		}
		go func() {
			_ = app.peerSrv.ListenAndServe(ctx, *portFlag)
		}()
	}

	mygo.App.SetName("tsdrop")
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) {
		app.quitting = true
		app.stopAllLocalFileServers()
		cancel()
	})
	mygo.App.WhenReady(app.onReady)

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func (a *desktopApp) onReady() {
	_ = mygo.App.Dock.SetIcon(appIconPNG)
	a.win = mygo.NewWindow(mygo.WindowOptions{
		Title:     "tsdrop",
		Width:     960,
		Height:    660,
		MinWidth:  720,
		MinHeight: 480,
		Content:   ui.View(a.view),
	})
	a.win.Center()

	a.win.OnClose(func(e *mygo.CloseEvent) {
		if !a.quitting {
			e.PreventDefault()
			a.win.Hide()
		}
	})

	a.setupTray()
	a.startEventWatcher()
	go a.periodicRefresh()
	go func() {
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(3 * time.Second):
			a.checkUpdateAsync(true)
		}
	}()
}

func (a *desktopApp) setupTray() {
	tray, err := mygo.NewTray(mygo.TrayOptions{
		Icon:           trayIconPNG,
		IconIsTemplate: false,
		ToolTip:        "tsdrop — Tailscale 文件与消息互传",
	})
	if err != nil {
		log.Printf("tray unavailable: %v", err)
		return
	}
	a.tray = tray

	menu := mygo.NewMenu([]*mygo.MenuItem{
		{Label: "显示 tsdrop 窗口", Click: func(*mygo.MenuItem, *mygo.Window) { a.showWindow() }},
		{Label: "打开收件箱", Click: func(*mygo.MenuItem, *mygo.Window) { _ = mygo.Shell.OpenPath(a.inbox) }},
		{Label: "工具箱", Click: func(*mygo.MenuItem, *mygo.Window) {
			a.activePane = paneTools
			a.showWindow()
			a.invalidate()
		}},
		{Label: "设置", Click: func(*mygo.MenuItem, *mygo.Window) {
			a.activePane = paneSettings
			a.showWindow()
			a.invalidate()
		}},
		{Label: "检查更新", Click: func(*mygo.MenuItem, *mygo.Window) { a.showWindow(); a.checkUpdateAsync(false) }},
		mygo.Separator(),
		{Label: "退出 tsdrop", Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
	})

	if runtime.GOOS == "linux" {
		tray.SetMenu(menu)
	} else {
		tray.OnClick(func() {
			if a.win.IsVisible() {
				a.win.Hide()
			} else {
				a.showWindow()
			}
		})
		tray.OnRightClick(func() {
			tray.SetMenu(menu)
			defer tray.SetMenu(nil)
			tray.PopUpMenu()
		})
	}
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		if a.tray != nil {
			a.tray.Destroy()
		}
	})
}

func (a *desktopApp) showWindow() {
	if a.win == nil {
		return
	}
	a.win.Show()
	a.win.Focus()
}

func (a *desktopApp) startEventWatcher() {
	if a.stopWatch != nil {
		a.stopWatch()
	}
	wctx, wcancel := context.WithCancel(a.ctx)
	a.stopWatch = wcancel
	evLog := a.evLog
	go func() {
		ch, unsub := evLog.Subscribe()
		defer unsub()
		for {
			select {
			case <-wctx.Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				mygo.RunOnMain(func() {
					a.onEvent(ev)
				})
			}
		}
	}()
}

func (a *desktopApp) onEvent(ev events.Event) {
	for _, x := range a.history {
		if x.ID == ev.ID {
			return
		}
	}
	a.history = append(a.history, ev)
	if len(a.history) > 500 {
		a.history = a.history[len(a.history)-500:]
	}
	if ev.Peer == a.selected {
		a.needScrollBottom = true
	}
	if ev.Dir == events.In {
		if ev.Peer != a.selected || !a.win.IsVisible() {
			a.unread[ev.Peer]++
		}
		summary := ev.Text
		if ev.Kind == events.KindFile {
			summary = fmt.Sprintf("收到文件：%s (%s)", ev.SavedAs, fmtBytes(ev.Size))
		}
		a.statusText = fmt.Sprintf("来自 %s：%s", ev.Peer, singleLineSummary(summary, 60))
		n := mygo.NewNotification(mygo.NotificationOptions{
			Title: "tsdrop · " + ev.Peer,
			Body:  summary,
			Image: appIconPNG,
		})
		n.OnClick(func() {
			mygo.RunOnMain(func() {
				a.selected = ev.Peer
				a.unread[ev.Peer] = 0
				a.needScrollBottom = true
				a.showWindow()
				a.win.Invalidate()
			})
		})
		_ = n.Show()
	}
	a.invalidate()
}

func (a *desktopApp) periodicRefresh() {
	a.refreshPeersAsync()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
			a.refreshPeersAsync()
		}
	}
}

func (a *desktopApp) refreshPeersAsync() {
	if a.ts == nil {
		return
	}
	mygo.RunOnMain(func() {
		a.refreshing = true
		a.invalidate()
	})
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		self, err := a.ts.Self(ctx)
		if err != nil {
			mygo.RunOnMain(func() {
				a.refreshing = false
				a.tsErr = err.Error()
				a.statusText = "Tailscale 未就绪：" + err.Error()
				a.invalidate()
			})
			return
		}
		peers, err := a.ts.Peers(ctx)
		if err != nil {
			mygo.RunOnMain(func() {
				a.refreshing = false
				a.tsErr = err.Error()
				a.statusText = "获取设备失败：" + err.Error()
				a.invalidate()
			})
			return
		}

		items := make([]peerItem, len(peers))
		var wg sync.WaitGroup
		for i, p := range peers {
			items[i] = peerItem{Peer: p}
			if !p.Online {
				continue
			}
			wg.Add(1)
			go func(idx int, peer tsclient.Peer) {
				defer wg.Done()
				if _, err := a.snd.Probe(ctx, peer); err == nil {
					items[idx].Ready = true
				}
			}(i, p)
		}
		wg.Wait()

		sort.Slice(items, func(i, j int) bool {
			if items[i].Ready != items[j].Ready {
				return items[i].Ready
			}
			if items[i].Online != items[j].Online {
				return items[i].Online
			}
			return items[i].Name < items[j].Name
		})

		mygo.RunOnMain(func() {
			a.refreshing = false
			a.tsErr = ""
			a.self = self
			a.peers = items
			if a.selected == "" && len(items) > 0 {
				a.selected = items[0].Name
				a.needScrollBottom = true
			}
			if strings.HasPrefix(a.statusText, "正在连接") || strings.HasPrefix(a.statusText, "Tailscale 未就绪") {
				a.statusText = "已就绪 · 监听端口 " + fmt.Sprint(a.port)
			}
			a.invalidate()
		})
	}()
}

func (a *desktopApp) selectedPeer() (peerItem, bool) {
	for _, p := range a.peers {
		if p.Name == a.selected {
			return p, true
		}
	}
	return peerItem{}, false
}

// handleClipboardPaste checks clipboard for files or images and stages them as
// attachments. Returns true if it consumed the paste (image/file), false to
// let normal text paste proceed.
func (a *desktopApp) handleClipboardPaste() bool {
	if paths, err := mygo.Clipboard.ReadFiles(); err == nil && len(paths) > 0 {
		added := a.stageFilePaths(paths)
		if added > 0 {
			a.statusText = fmt.Sprintf("已粘贴 %d 个文件到待发送列表", added)
			a.invalidate()
			return true
		}
	}
	if imgBytes := mygo.Clipboard.ReadImage(); len(imgBytes) > 0 {
		thumb, _ := ui.DecodeBitmapScaled(imgBytes, 112)
		name := fmt.Sprintf("image-%s.png", time.Now().Format("20060102-150405"))
		a.attachments = append(a.attachments, &pendingAttachment{
			ID:      events.NewID(),
			Name:    name,
			Data:    imgBytes,
			Size:    int64(len(imgBytes)),
			IsImage: true,
			Thumb:   thumb,
		})
		a.statusText = fmt.Sprintf("已粘贴剪贴板图片 %s (%s)，按回车或点发送即可传输", name, fmtBytes(int64(len(imgBytes))))
		a.invalidate()
		return true
	}
	return false
}

func (a *desktopApp) stageFilePaths(paths []string) int {
	added := 0
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			continue
		}
		att := &pendingAttachment{
			ID:      events.NewID(),
			Name:    filepath.Base(p),
			Path:    p,
			Size:    st.Size(),
			IsImage: isImageExt(p),
		}
		if att.IsImage && st.Size() <= 25<<20 {
			if raw, err := os.ReadFile(p); err == nil {
				att.Thumb, _ = ui.DecodeBitmapScaled(raw, 112)
			}
		}
		a.attachments = append(a.attachments, att)
		added++
	}
	return added
}

func (a *desktopApp) removeAttachment(id string) {
	next := a.attachments[:0]
	for _, att := range a.attachments {
		if att.ID != id {
			next = append(next, att)
		}
	}
	a.attachments = next
}

func (a *desktopApp) pickFiles() {
	peer, ok := a.selectedPeer()
	if !ok {
		a.statusText = "请先在左侧选择一台目标设备"
		a.invalidate()
		return
	}
	go func(targetName string) {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   a.win,
			Title:    "选择要发送给 " + targetName + " 的文件",
			Multiple: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		mygo.RunOnMain(func() {
			if n := a.stageFilePaths(paths); n > 0 {
				a.statusText = fmt.Sprintf("已添加 %d 个文件，按回车或点发送按钮传输", n)
				a.msgHandle.Focus()
				a.invalidate()
			}
		})
	}(peer.Name)
}

// sendComposer sends any staged attachments and/or text message.
func (a *desktopApp) sendComposer() {
	peer, ok := a.selectedPeer()
	if !ok || a.sending {
		return
	}
	text := strings.TrimSpace(a.draft)
	atts := a.attachments
	if text == "" && len(atts) == 0 {
		return
	}

	a.sending = true
	a.draft = ""
	a.attachments = nil
	a.statusText = "正在发送给 " + peer.Name + "…"
	a.invalidate()

	go func(target tsclient.Peer, body string, files []*pendingAttachment) {
		var errs []string
		for _, att := range files {
			if err := a.sendOneAttachment(target, att); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", att.Name, err))
			}
		}
		if body != "" {
			if _, err := a.snd.SendMessage(a.ctx, target, body); err != nil {
				errs = append(errs, "消息: "+err.Error())
			} else {
				_, _ = a.evLog.Add(events.Event{
					Dir: events.Out, Kind: events.KindMessage,
					Peer: target.Name, PeerOS: target.OS, Text: body,
				})
			}
		}
		mygo.RunOnMain(func() {
			a.sending = false
			if len(errs) > 0 {
				a.statusText = "部分发送失败：" + strings.Join(errs, "；")
			} else {
				a.statusText = "已发送给 " + target.Name
			}
			a.invalidate()
		})
	}(peer.Peer, text, atts)
}

func (a *desktopApp) sendOneAttachment(target tsclient.Peer, att *pendingAttachment) error {
	trID := events.NewID()
	mygo.RunOnMain(func() {
		a.transfers = append(a.transfers, &transferState{
			ID: trID, Peer: target.Name, FileName: att.Name, Total: att.Size,
		})
		a.invalidate()
	})
	defer mygo.RunOnMain(func() {
		next := a.transfers[:0]
		for _, tr := range a.transfers {
			if tr.ID != trID {
				next = append(next, tr)
			}
		}
		a.transfers = next
		a.invalidate()
	})

	prog := func(sent, tot int64) {
		mygo.RunOnMain(func() {
			for _, tr := range a.transfers {
				if tr.ID == trID {
					tr.Sent = sent
					tr.Total = tot
					break
				}
			}
			a.invalidate()
		})
	}

	var (
		saved peerapi.Saved
		err   error
	)
	if len(att.Data) > 0 {
		saved, err = a.snd.SendStream(a.ctx, target, att.Name, bytes.NewReader(att.Data), int64(len(att.Data)), prog)
	} else {
		saved, err = a.snd.SendFile(a.ctx, target, att.Path, prog)
	}
	if err != nil {
		return err
	}
	_, _ = a.evLog.Add(events.Event{
		Dir: events.Out, Kind: events.KindFile,
		Peer: target.Name, PeerOS: target.OS,
		FileName: att.Name, SavedAs: saved.Name, Size: saved.Size, SHA256: saved.SHA256,
	})
	return nil
}

func (a *desktopApp) checkUpdateAsync(silent bool) {
	if a.checkingUpdate || a.updating {
		return
	}
	mygo.RunOnMain(func() {
		a.checkingUpdate = true
		if !silent {
			a.statusText = "正在检查更新…"
		}
		a.invalidate()
	})
	go func() {
		rel, err := updater.Check(a.ctx, updater.DefaultRepo, version)
		mygo.RunOnMain(func() {
			a.checkingUpdate = false
			if err != nil {
				if !silent {
					a.statusText = "检查更新失败：" + err.Error()
				}
			} else if rel != nil {
				a.availableUpdate = rel
				a.statusText = fmt.Sprintf("发现新版本 %s，点击左上角按钮即可一键升级", rel.TagName)
			} else if !silent {
				a.statusText = fmt.Sprintf("当前已是最新版本 (v%s)", version)
			}
			a.invalidate()
		})
	}()
}

func (a *desktopApp) applyUpdateAsync() {
	rel := a.availableUpdate
	if rel == nil || a.updating {
		return
	}
	a.updating = true
	a.updateProgress = 0
	a.statusText = fmt.Sprintf("正在下载 %s…", rel.TagName)
	a.invalidate()

	go func() {
		err := updater.Apply(a.ctx, rel, func(done, total int64) {
			pct := 0.0
			if total > 0 {
				pct = float64(done) / float64(total)
			}
			mygo.RunOnMain(func() {
				a.updateProgress = pct
				a.statusText = fmt.Sprintf("正在下载 %s… %.0f%% (%s / %s)", rel.TagName, pct*100, fmtBytes(done), fmtBytes(total))
				a.invalidate()
			})
		})
		mygo.RunOnMain(func() {
			if err != nil {
				a.updating = false
				a.statusText = "更新失败：" + err.Error()
				a.invalidate()
				return
			}
			a.statusText = "更新完成，正在重启…"
			a.invalidate()
			mygo.App.Quit()
		})
	}()
}

func (a *desktopApp) pingOneAsync(p peerItem) {
	if a.ts == nil || !p.Online {
		return
	}
	ip, ok := p.PrimaryIP()
	if !ok {
		return
	}
	a.pingResults[p.Name] = pingState{Loading: true}
	a.statusText = fmt.Sprintf("正在测速 %s (%s)…", p.Name, ip)
	a.invalidate()

	go func(name string, targetIP tsclient.Peer) {
		addr, _ := targetIP.PrimaryIP()
		res, err := a.ts.Ping(a.ctx, addr)
		mygo.RunOnMain(func() {
			if err != nil {
				a.pingResults[name] = pingState{Done: true, Err: err.Error()}
				a.statusText = fmt.Sprintf("测速 %s 失败：%v", name, err)
			} else {
				a.pingResults[name] = pingState{
					Done:     true,
					Latency:  res.Latency,
					Direct:   res.Direct,
					Relay:    res.Relay,
					Endpoint: res.Endpoint,
				}
				a.statusText = fmt.Sprintf("%s 测速完成：%s", name, formatPingLong(a.pingResults[name]))
			}
			a.invalidate()
		})
	}(p.Name, p.Peer)
}

func (a *desktopApp) pingAllOnlineAsync() {
	if a.ts == nil || a.pingingAll {
		return
	}
	var targets []peerItem
	for _, p := range a.peers {
		if p.Online {
			targets = append(targets, p)
			a.pingResults[p.Name] = pingState{Loading: true}
		}
	}
	if len(targets) == 0 {
		a.statusText = "没有可测速的在线设备"
		a.invalidate()
		return
	}
	a.pingingAll = true
	a.statusText = fmt.Sprintf("正在并发测速 %d 台在线设备…", len(targets))
	a.invalidate()

	go func() {
		var wg sync.WaitGroup
		for _, t := range targets {
			t := t
			ip, ok := t.PrimaryIP()
			if !ok {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, err := a.ts.Ping(a.ctx, ip)
				mygo.RunOnMain(func() {
					if err != nil {
						a.pingResults[t.Name] = pingState{Done: true, Err: err.Error()}
					} else {
						a.pingResults[t.Name] = pingState{
							Done:     true,
							Latency:  res.Latency,
							Direct:   res.Direct,
							Relay:    res.Relay,
							Endpoint: res.Endpoint,
						}
					}
					a.invalidate()
				})
			}()
		}
		wg.Wait()
		mygo.RunOnMain(func() {
			a.pingingAll = false
			a.statusText = fmt.Sprintf("已完成 %d 台在线设备测速", len(targets))
			a.invalidate()
		})
	}()
}

func (a *desktopApp) setSSHUser(peerName, user string) {
	if a.sshUsers == nil {
		a.sshUsers = map[string]string{}
	}
	user = strings.TrimSpace(user)
	if user == "" {
		delete(a.sshUsers, peerName)
	} else {
		a.sshUsers[peerName] = user
	}
	cfg := config.Config{SSHUsers: a.sshUsers}
	if a.inbox != defaultInbox() {
		cfg.Inbox = a.inbox
	}
	_ = config.Save(cfg)
}

func (a *desktopApp) invalidate() {
	if a.win != nil {
		a.win.Invalidate()
	}
}

func (a *desktopApp) view(c *ui.Context) {
	if c.Shortcut(ui.Cmd, ui.KeyW) {
		a.win.Hide()
	}
	c.OnShortcut(ui.Cmd, ui.KeyQ, mygo.App.Quit)
	if c.Shortcut(ui.Cmd, ui.KeyR) {
		a.refreshPeersAsync()
	}
	// Allow Cmd/Ctrl+V anywhere in the window to paste clipboard images/files.
	if c.Shortcut(ui.Cmd, ui.KeyV) {
		a.handleClipboardPaste()
	}

	pal := paletteFor(c.Theme().Dark)

	ui.Row(c).Fill().Background(pal.mainBg).Children(func() {
		// Left sidebar
		ui.Column(c).Width(258).FillHeight().Background(pal.sidebarBg).BorderEndWidth(1).BorderColor(pal.border).Children(func() {
			// Brand header with pigeon logo
			ui.Row(c).Padding(14, 14, 10, 14).Gap(10).AlignItems(ui.Center).Children(func() {
				if a.logoBitmap != nil {
					ui.Image(c, a.logoBitmap).Width(34).Height(34).Radius(8)
				}
				ui.Column(c).Grow(1).Gap(2).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						ui.Text(c, "tsdrop").FontSize(16).Bold().TextColor(pal.text)
						ui.Spacer(c)
						if a.availableUpdate != nil {
							updBtn := ui.Row(c.Key("upd-btn")).Padding(2, 8).Radius(10).Gap(4).AlignItems(ui.Center).Background(pal.coral)
							if updBtn.Hovered() && !a.updating {
								updBtn.Opacity(0.9)
							}
							if updBtn.Clicked() && !a.updating {
								a.applyUpdateAsync()
							}
							updBtn.Children(func() {
								ui.Icon(c, iconDownload).Width(11).Height(11).TextColor(ui.Hex("#ffffff"))
								lbl := "升级 " + a.availableUpdate.TagName
								if a.updating {
									lbl = fmt.Sprintf("%.0f%%", a.updateProgress*100)
								}
								ui.Text(c, lbl).FontSize(10).Bold().TextColor(ui.Hex("#ffffff"))
							})
						} else {
							verBtn := ui.Box(c.Key("ver-btn")).Padding(2, 6).Radius(6)
							if verBtn.Hovered() && !a.checkingUpdate {
								verBtn.Background(pal.soft)
							}
							if verBtn.Clicked() && !a.checkingUpdate {
								a.checkUpdateAsync(false)
							}
							verBtn.Children(func() {
								lbl := "v" + version
								if a.checkingUpdate {
									lbl = "检查中…"
								}
								ui.Text(c, lbl).FontSize(10).TextColor(pal.muted)
							})
						}
					})
					selfLine := "正在连接 Tailscale…"
					if a.tsErr != "" {
						selfLine = "Tailscale 未就绪"
					} else if a.self.Name != "" {
						ip, _ := a.self.PrimaryIP()
						selfLine = fmt.Sprintf("%s · %s", a.self.Name, ip)
					}
					selfTxt := ui.Text(c.Key("self-line"), selfLine).FontSize(11).TextColor(pal.muted).Selectable()
					a.attachSelectCopyMenu(selfTxt, selfLine, nil)
				})
			})

			// Sidebar action buttons: Refresh / Speed Test / Inbox
			ui.Row(c).Padding(0, 12, 10, 12).Gap(6).Children(func() {
				refreshBtn := ui.Row(c.Key("refresh")).Grow(1).Padding(6, 6).Radius(8).Gap(4).
					AlignItems(ui.Center).Justify(ui.Center).Border(1, pal.border).Background(pal.mainBg)
				if refreshBtn.Hovered() && !a.refreshing {
					refreshBtn.Background(pal.soft)
				}
				if refreshBtn.Clicked() && !a.refreshing {
					a.refreshPeersAsync()
				}
				refreshBtn.Children(func() {
					ui.Icon(c, iconRefresh).Width(13).Height(13).TextColor(pal.primary)
					lbl := "刷新"
					if a.refreshing {
						lbl = "刷新中"
					}
					ui.Text(c, lbl).FontSize(11).TextColor(pal.text)
				})

				pingBtn := ui.Row(c.Key("ping-all")).Grow(1).Padding(6, 6).Radius(8).Gap(4).
					AlignItems(ui.Center).Justify(ui.Center).Border(1, pal.border).Background(pal.mainBg)
				if pingBtn.Hovered() && !a.pingingAll {
					pingBtn.Background(pal.soft)
				}
				if pingBtn.Clicked() && !a.pingingAll {
					a.pingAllOnlineAsync()
				}
				pingBtn.Children(func() {
					ui.Icon(c, iconGauge).Width(13).Height(13).TextColor(pal.primary)
					lbl := "测速"
					if a.pingingAll {
						lbl = "测速中"
					}
					ui.Text(c, lbl).FontSize(11).TextColor(pal.text)
				})

				inboxBtn := ui.Row(c.Key("inbox")).Grow(1).Padding(6, 6).Radius(8).Gap(4).
					AlignItems(ui.Center).Justify(ui.Center).Border(1, pal.border).Background(pal.mainBg)
				if inboxBtn.Hovered() {
					inboxBtn.Background(pal.soft)
				}
				if inboxBtn.Clicked() {
					_ = mygo.Shell.OpenPath(a.inbox)
				}
				inboxBtn.Children(func() {
					ui.Icon(c, iconFolder).Width(13).Height(13).TextColor(pal.primary)
					ui.Text(c, "收件箱").FontSize(11).TextColor(pal.text)
				})
			})

			ui.Divider(c)

			// Grouped & collapsible peer list: Ready (can transfer) vs Unavailable/Offline
			var readyPeers, unavailablePeers []peerItem
			for _, p := range a.peers {
				if p.Ready {
					readyPeers = append(readyPeers, p)
				} else {
					unavailablePeers = append(unavailablePeers, p)
				}
			}
			ui.Scroll(c.Key("peers-scroll")).Grow(1).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Padding(6, 8, 8, 8).Gap(4).Children(func() {
					if len(a.peers) == 0 {
						ui.Box(c).Padding(16).Children(func() {
							ui.Text(c, "暂无其他设备").FontSize(12).TextColor(pal.muted)
						})
						return
					}
					a.renderPeerGroup(c, "ready", fmt.Sprintf("可用设备 (%d)", len(readyPeers)), readyPeers, &a.onlineCollapsed, pal)
					if len(unavailablePeers) > 0 {
						a.renderPeerGroup(c, "unavailable", fmt.Sprintf("不可用 / 离线 (%d)", len(unavailablePeers)), unavailablePeers, &a.offlineCollapsed, pal)
					}
				})
			})

			ui.Divider(c)
			ui.Row(c).Padding(8, 10).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Row(c).Grow(1).Gap(6).AlignItems(ui.Center).Children(func() {
					legendDot(c, ui.Hex("#16a34a"), "就绪", pal.muted)
					legendDot(c, ui.Hex("#d97706"), "未装", pal.muted)
				})
				toolsBtn := ui.Row(c.Key("open-tools")).Padding(5, 8).Radius(8).Gap(4).AlignItems(ui.Center)
				if a.activePane == paneTools {
					toolsBtn.Background(pal.soft).Border(1, pal.primary.Alpha(0.5))
				} else if toolsBtn.Hovered() {
					toolsBtn.Background(pal.soft)
				}
				if toolsBtn.Clicked() {
					if a.activePane == paneTools {
						a.activePane = paneChat
					} else {
						a.activePane = paneTools
						if a.toolsTab == 0 && a.netcheckReport == nil && !a.netcheckRunning {
							a.runNetcheckAsync()
						} else if a.toolsTab == 1 {
							a.refreshServeAsync()
						}
					}
				}
				toolsBtn.Children(func() {
					icCol := pal.muted
					if a.activePane == paneTools {
						icCol = pal.primary
					}
					ui.Icon(c, iconWrench).Width(13).Height(13).TextColor(icCol)
					ui.Text(c, "工具").FontSize(11).Bold().TextColor(pal.text)
				})

				setBtn := ui.Row(c.Key("open-settings")).Padding(5, 8).Radius(8).Gap(4).AlignItems(ui.Center)
				if a.activePane == paneSettings {
					setBtn.Background(pal.soft).Border(1, pal.primary.Alpha(0.5))
				} else if setBtn.Hovered() {
					setBtn.Background(pal.soft)
				}
				if setBtn.Clicked() {
					if a.activePane == paneSettings {
						a.activePane = paneChat
					} else {
						a.activePane = paneSettings
					}
				}
				setBtn.Children(func() {
					icCol := pal.muted
					if a.activePane == paneSettings {
						icCol = pal.primary
					}
					ui.Icon(c, iconSettings).Width(13).Height(13).TextColor(icCol)
					ui.Text(c, "设置").FontSize(11).Bold().TextColor(pal.text)
					if a.availableUpdate != nil {
						ui.Box(c).Width(6).Height(6).Radius(3).Background(pal.coral)
					}
				})
			})
		})

		// Right pane: Settings, Toolbox, or Chat
		if a.activePane == paneSettings {
			a.renderSettingsPane(c, pal)
			return
		}
		if a.activePane == paneTools {
			a.renderToolsPane(c, pal)
			return
		}

		// Right main pane (entire pane accepts file drag & drop)
		dropOpts := transfer.DropOptions{
			Formats:    []transfer.Format{transfer.FileList},
			Operations: transfer.Copy,
		}
		mainPane := ui.Column(c.Key("main-drop")).Grow(1).MinWidth(0).FillHeight().Clip().Background(pal.mainBg)
		if _, over := ui.DataDragOver(mainPane, dropOpts); over {
			mainPane.Border(2, pal.primary).Background(pal.soft.Alpha(0.5))
		}
		if drop, ok := ui.DropData(mainPane, dropOpts); ok {
			if paths, err := drop.Data.Files(); err == nil && len(paths) > 0 {
				if n := a.stageFilePaths(paths); n > 0 {
					a.statusText = fmt.Sprintf("已拖入 %d 个文件，按回车或点发送即可传输", n)
					a.msgHandle.Focus()
				}
			}
		}

		mainPane.Children(func() {
			peer, hasPeer := a.selectedPeer()

			// Header
			ui.Row(c).FillWidth().MinWidth(0).Padding(14, 18).AlignItems(ui.Center).Gap(10).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Clip().Gap(2).Children(func() {
					if hasPeer {
						hdrName := ui.Text(c.Key("hdr-name"), peer.Name).FontSize(16).Bold().TextColor(pal.text).Selectable()
						a.attachSelectCopyMenu(hdrName, peer.Name, nil)
						ip, _ := peer.PrimaryIP()
						sub := fmt.Sprintf("%s · %s", peer.OS, ip)
						if ps, ok := a.pingResults[peer.Name]; ok && (ps.Done || ps.Loading) {
							sub += " · " + formatPingLong(ps)
						} else if peer.CurAddr != "" {
							sub += " · P2P 直连"
						} else if peer.Relay != "" {
							sub += fmt.Sprintf(" · DERP(%s)", peer.Relay)
						}
						hdrSub := ui.Text(c.Key("hdr-sub"), sub).FontSize(11).TextColor(pal.muted).Selectable()
						a.attachSelectCopyMenu(hdrSub, sub, nil)
					} else {
						ui.Text(c, "请选择左侧设备").FontSize(16).Bold().TextColor(pal.text)
						ui.Text(c, "同一 Tailnet 内点对点加密传输文件与消息").FontSize(11).TextColor(pal.muted)
					}
				})
				if hasPeer {
					if peer.Online && !strings.EqualFold(peer.OS, "windows") {
						sshBtn := ui.Row(c.Key("ssh-one")).Padding(4, 9).Radius(8).Gap(4).
							AlignItems(ui.Center).Border(1, pal.border).Background(pal.cardBg)
						if sshBtn.Hovered() {
							sshBtn.Background(pal.soft)
						}
						if sshBtn.Clicked() {
							a.openPeerSSH(peer)
						}
						sshBtn.Children(func() {
							ui.Icon(c, iconTerminal).Width(13).Height(13).TextColor(pal.primary)
							ui.Text(c, "SSH").FontSize(11).TextColor(pal.text)
						})
					}
					detBtn := ui.Row(c.Key("detail-one")).Padding(4, 9).Radius(8).Gap(4).
						AlignItems(ui.Center).Border(1, pal.border).Background(pal.cardBg)
					if a.showPeerDetail {
						detBtn.Background(pal.soft).Border(1, pal.primary.Alpha(0.5))
					} else if detBtn.Hovered() {
						detBtn.Background(pal.soft)
					}
					if detBtn.Clicked() {
						a.showPeerDetail = !a.showPeerDetail
						if a.showPeerDetail {
							a.loadPeerDetailAsync(peer)
						}
					}
					detBtn.Children(func() {
						ui.Icon(c, iconInfo).Width(13).Height(13).TextColor(pal.primary)
						ui.Text(c, "详情").FontSize(11).TextColor(pal.text)
					})
					if peer.Online {
						ps := a.pingResults[peer.Name]
						pBtn := ui.Row(c.Key("ping-one")).Padding(4, 9).Radius(8).Gap(4).
							AlignItems(ui.Center).Border(1, pal.border).Background(pal.cardBg)
						if pBtn.Hovered() && !ps.Loading {
							pBtn.Background(pal.soft)
						}
						if pBtn.Clicked() && !ps.Loading {
							a.pingOneAsync(peer)
						}
						pBtn.Children(func() {
							ui.Icon(c, iconGauge).Width(13).Height(13).TextColor(pal.primary)
							lbl := "测速"
							if ps.Loading {
								lbl = "测速中…"
							}
							ui.Text(c, lbl).FontSize(11).TextColor(pal.text)
						})
					}
					lbl, col := peerBadge(peer)
					ui.Box(c).Padding(4, 10).Radius(12).Background(col.Alpha(0.14)).Children(func() {
						ui.Text(c, lbl).FontSize(11).Bold().TextColor(col)
					})
				}
			})
			ui.Divider(c)
			if hasPeer && a.showPeerDetail {
				a.renderPeerDetailDrawer(c, peer, pal)
			}

			// Timeline
			if a.needScrollBottom {
				a.timelineScroll.Y = math.MaxFloat32
				a.needScrollBottom = false
			}
			ui.Scroll(c.Key("timeline-" + a.selected)).TrackScroll(&a.timelineScroll).Grow(1).MinWidth(0).FillWidth().Children(func() {
				ui.Column(c).FillWidth().MinWidth(0).Padding(16, 18).Gap(10).Children(func() {
					if !hasPeer {
						ui.Box(c).FillWidth().Padding(48, 16).Center().Children(func() {
							ui.Text(c, "从左侧选择一台设备，即可发送消息、粘贴截图或拖拽文件。").TextColor(pal.muted)
						})
						return
					}
					count := 0
					for _, ev := range a.history {
						if ev.Peer != peer.Name {
							continue
						}
						count++
						a.renderEventBubble(c, ev, pal)
					}
					if count == 0 {
						ui.Box(c).FillWidth().Padding(48, 16).Center().Children(func() {
							ui.Textf(c, "暂无与 %s 的收发记录，支持直接拖入文件或 Ctrl/Cmd+V 粘贴截图", peer.Name).TextColor(pal.muted)
						})
					}
				})
			})

			// Active file transfers
			if len(a.transfers) > 0 {
				ui.Divider(c)
				ui.Column(c).FillWidth().Padding(8, 18).Gap(6).Background(pal.sidebarBg).Children(func() {
					for _, tr := range a.transfers {
						pct := 0.0
						if tr.Total > 0 {
							pct = float64(tr.Sent) / float64(tr.Total)
						}
						ui.Column(c).FillWidth().Gap(4).Children(func() {
							ui.Row(c).FillWidth().Children(func() {
								ui.Textf(c, "发送给 %s：%s", tr.Peer, tr.FileName).FontSize(12).TextColor(pal.text)
								ui.Spacer(c)
								ui.Textf(c, "%s / %s (%.0f%%)", fmtBytes(tr.Sent), fmtBytes(tr.Total), pct*100).FontSize(11).TextColor(pal.muted)
							})
							ui.Progress(c.Key("prog-"+tr.ID), pct).FillWidth()
						})
					}
				})
			}

			// AGY-style spacious composer card:
			// [ Attachments strip ]
			// [ Borderless multiline text area ]
			// [ (+) left toolbar              (->) circular send button ]
			ui.Column(c).FillWidth().Padding(8, 20, 14, 20).Children(func() {
				ui.Column(c).FillWidth().Radius(18).Border(1.5, pal.border).Background(pal.mainBg).Padding(12, 14, 10, 14).Gap(8).Children(func() {
					// 1. Staged attachments preview strip (top)
					if len(a.attachments) > 0 {
						ui.ScrollHorizontal(c.Key("att-strip")).FillWidth().Children(func() {
							ui.Row(c).Padding(0, 0, 4, 0).Gap(10).AlignItems(ui.Center).Children(func() {
								for _, att := range a.attachments {
									att := att
									a.renderAttachmentChip(c, att, pal)
								}
							})
						})
						ui.Divider(c)
					}

					// 2. Borderless multiline text input: starts at 1 line, grows up to 5 lines, then scrolls
					ui.TextAreaBase(c.Key("msg-input"), &a.draft).
						FillWidth().
						Lines(1, 5).
						Padding(2, 4).
						FontSize(14).
						TextColor(pal.text).
						Bind(&a.msgHandle).
						Disabled(!hasPeer).
						Placeholder("输入消息…（Enter 发送，Shift+Enter 换行，Ctrl/Cmd+V 粘贴截图）").
						OnPaste(func(_ string) bool {
							return a.handleClipboardPaste()
						}).
						OnTextKey(func(k ui.TextKey) bool {
							if k.Key == ui.KeyEnter && k.Mods == 0 {
								a.sendComposer()
								return true
							}
							return false
						})

					// 3. Bottom toolbar: [ + ]  ...  [ -> ]
					ui.Row(c).FillWidth().Padding(2, 0, 0, 0).Gap(8).AlignItems(ui.Center).Children(func() {
						plusBtn := ui.Box(c.Key("pick-file")).Width(32).Height(32).Radius(16).Center()
						if hasPeer {
							if plusBtn.Hovered() {
								plusBtn.Background(pal.soft)
							}
							if plusBtn.Clicked() {
								a.pickFiles()
							}
						}
						plusBtn.Children(func() {
							col := pal.text
							if !hasPeer {
								col = pal.muted.Alpha(0.5)
							}
							ui.Icon(c, iconPlus).Width(18).Height(18).TextColor(col)
						})

						if hasPeer {
							ui.Textf(c, "发给 %s", peer.Name).FontSize(12).TextColor(pal.muted)
						}
						ui.Spacer(c)

						// Circular send arrow button (AGY style, brand primary color)
						canSend := hasPeer && !a.sending && (strings.TrimSpace(a.draft) != "" || len(a.attachments) > 0)
						sendBtn := ui.Box(c.Key("send-btn")).Width(34).Height(34).Radius(17).Center()
						if canSend {
							bg := pal.primary
							if sendBtn.Hovered() {
								bg = pal.primaryDark
							}
							sendBtn.Background(bg)
							if sendBtn.Clicked() {
								a.sendComposer()
							}
						} else {
							sendBtn.Background(pal.border)
						}
						sendBtn.Children(func() {
							icCol := pal.primaryText
							if !canSend {
								icCol = pal.muted
							}
							ui.Icon(c, iconSend).Width(17).Height(17).TextColor(icCol)
						})
					})
				})
			})

			// Footer status bar (strictly single-line so long messages never push layout)
			ui.Row(c).FillWidth().MinWidth(0).Padding(5, 18, 8, 18).Gap(12).AlignItems(ui.Center).Background(pal.sidebarBg).Children(func() {
				ui.Text(c, singleLineSummary(a.statusText, 80)).FontSize(11).TextColor(pal.muted).Grow(1).MinWidth(0).SingleLine().MaxLines(1)
				ui.Text(c, "关闭窗口将隐藏到托盘").FontSize(11).TextColor(pal.muted).Shrink(0)
			})
		})
	})
}

func (a *desktopApp) renderAttachmentChip(c *ui.Context, att *pendingAttachment, pal brandPalette) {
	// Image attachment: clean square thumbnail with floating circular X button at top-right (AGY style).
	if att.Thumb != nil {
		ui.Box(c.Key("att-" + att.ID)).Width(64).Height(64).Padding(6, 6, 0, 0).Children(func() {
			ui.Box(c).Width(56).Height(56).Radius(10).Border(1, pal.border).Background(pal.cardBg).Center().Children(func() {
				ui.Image(c, att.Thumb).Width(54).Height(54).Radius(9)
			})
			rm := ui.Box(c.Key("rm-"+att.ID)).Absolute().Top(0).Right(0).Width(20).Height(20).Radius(10).
				Border(1, pal.border).Background(pal.mainBg).Center()
			if rm.Hovered() {
				rm.Background(pal.coral).Border(1, pal.coral)
			}
			if rm.Clicked() {
				a.removeAttachment(att.ID)
			}
			rm.Children(func() {
				col := pal.text
				if rm.Hovered() {
					col = ui.Hex("#ffffff")
				}
				ui.Icon(c, iconX).Width(11).Height(11).TextColor(col)
			})
		})
		return
	}

	// Non-image file attachment: keep file icon, name, size, and remove button.
	ui.Row(c.Key("att-"+att.ID)).Padding(6, 8).Radius(10).Gap(8).
		AlignItems(ui.Center).Background(pal.cardBg).Border(1, pal.border).Children(func() {
		ui.Box(c).Width(34).Height(34).Radius(8).Background(pal.soft).Center().Children(func() {
			ui.Icon(c, iconFile).Width(16).Height(16).TextColor(pal.primary)
		})
		ui.Column(c).MaxWidth(150).Gap(2).Children(func() {
			ui.Text(c, att.Name).FontSize(12).Bold().TextColor(pal.text)
			ui.Text(c, fmtBytes(att.Size)).FontSize(10).TextColor(pal.muted)
		})
		rm := ui.Box(c.Key("rm-"+att.ID)).Width(22).Height(22).Radius(11).Center()
		if rm.Hovered() {
			rm.Background(pal.coral.Alpha(0.15))
		}
		if rm.Clicked() {
			a.removeAttachment(att.ID)
		}
		rm.Children(func() {
			col := pal.muted
			if rm.Hovered() {
				col = pal.coral
			}
			ui.Icon(c, iconX).Width(13).Height(13).TextColor(col)
		})
	})
}

func (a *desktopApp) renderEventBubble(c *ui.Context, ev events.Event, pal brandPalette) {
	isOut := ev.Dir == events.Out
	align := ui.Start
	bg := pal.cardBg
	fg := pal.text
	metaColor := pal.muted
	if isOut {
		align = ui.End
		bg = pal.primary
		fg = pal.primaryText
		metaColor = pal.primaryText.Alpha(0.82)
	}

	ui.Column(c.Key("ev-" + ev.ID)).FillWidth().MinWidth(0).AlignItems(align).Gap(3).Children(func() {
		bubble := ui.Column(c.Key("bub-" + ev.ID)).
			MinWidth(0).
			MaxWidthPercent(76).
			Clip().
			Padding(10, 14).
			Radius(12).
			Background(bg).
			Gap(4)
		if !isOut {
			bubble.Border(1, pal.border)
		}

		// Highlight the whole bubble when its context menu is open (WeChat style).
		highlightBubble := func() {
			if isOut {
				bubble.Background(pal.primaryDark).Border(1, pal.primaryDark)
			} else {
				selBg := ui.Hex("#E3DAD0")
				if c.Theme().Dark {
					selBg = ui.Hex("#38312B")
				}
				bubble.Background(selBg).Border(1, pal.primary.Alpha(0.45))
			}
		}

		if ev.Kind == events.KindFile {
			name := ev.SavedAs
			if name == "" {
				name = ev.FileName
			}
			ic := iconFile
			if isImageExt(name) {
				ic = iconImage
			}
			var fnTxt ui.Element
			bubble.Children(func() {
				ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, ic).Width(16).Height(16).TextColor(fg)
					fnTxt = ui.Text(c.Key("fname-"+ev.ID), name).FontSize(13).Bold().TextColor(fg).Wrap().Selectable()
				})
				var parts []string
				parts = append(parts, fmtBytes(ev.Size))
				if len(ev.SHA256) >= 8 {
					parts = append(parts, "sha256:"+ev.SHA256[:8])
				}
				if ev.Error != "" {
					parts = append(parts, "失败: "+ev.Error)
				} else if isOut {
					parts = append(parts, "已发送 ✓")
				} else {
					parts = append(parts, "已保存 · 点击定位文件")
				}
				ui.Text(c, strings.Join(parts, " · ")).FontSize(11).TextColor(metaColor)
			})
			if !isOut && ev.SavedAs != "" && bubble.Clicked() {
				mygo.Shell.ShowItemInFolder(filepath.Join(a.inbox, ev.SavedAs))
			}
			bubble.ContextMenu(func(m *ui.Menu) {
				highlightBubble()
				if !isOut && ev.SavedAs != "" {
					if m.Item("在文件夹中显示").Chosen() {
						mygo.Shell.ShowItemInFolder(filepath.Join(a.inbox, ev.SavedAs))
					}
					m.Separator()
				}
				if m.Item("复制文件名").Shortcut(ui.Cmd, ui.KeyC).Chosen() {
					mygo.Clipboard.WriteText(name)
					a.statusText = "已复制文件名"
				}
			})
			a.attachSelectCopyMenu(fnTxt, name, highlightBubble)
		} else {
			var msgTxt ui.Element
			bubble.Children(func() {
				msgTxt = ui.Text(c.Key("txt-"+ev.ID), ev.Text).MinWidth(0).FontSize(13).TextColor(fg).Wrap().Selectable()
			})
			a.attachSelectCopyMenu(msgTxt, ev.Text, highlightBubble)
			// Also attach to the bubble container so right-clicking its padding works too.
			bubble.ContextMenu(func(m *ui.Menu) {
				highlightBubble()
				msgTxt.SetTextSelection(0, len(ev.Text))
				if m.Item("复制").Shortcut(ui.Cmd, ui.KeyC).Chosen() {
					mygo.Clipboard.WriteText(ev.Text)
					a.statusText = "已复制到剪贴板"
				}
				m.Separator()
				if m.Item("全选").Shortcut(ui.Cmd, ui.KeyA).Chosen() {
					msgTxt.SetTextSelection(0, len(ev.Text))
				}
			})
		}

		ui.Text(c, ev.Time.Local().Format("15:04:05")).FontSize(10).TextColor(pal.muted)
	})
}

func isImageExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	}
	return false
}

func legendDot(c *ui.Context, col ui.Color, label string, textCol ui.Color) {
	ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
		ui.Box(c).Width(7).Height(7).Radius(4).Background(col)
		ui.Text(c, label).FontSize(10).TextColor(textCol)
	})
}

func peerDotColor(p peerItem) ui.Color {
	if p.Ready {
		return ui.Hex("#16a34a")
	}
	if p.Online {
		return ui.Hex("#d97706")
	}
	return ui.Hex("#94a3b8")
}

func peerBadge(p peerItem) (string, ui.Color) {
	if p.Ready {
		return "tsdrop 就绪", ui.Hex("#16a34a")
	}
	if p.Online {
		return "在线 · 未运行 tsdrop", ui.Hex("#d97706")
	}
	return "离线", ui.Hex("#94a3b8")
}

func fmtBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func (a *desktopApp) renderPeerGroup(c *ui.Context, key, title string, list []peerItem, collapsed *bool, pal brandPalette) {
	hdr := ui.Row(c.Key("grp-"+key)).FillWidth().Padding(5, 6).Radius(6).Gap(5).AlignItems(ui.Center)
	if hdr.Hovered() {
		hdr.Background(pal.soft)
	}
	if hdr.Clicked() {
		*collapsed = !*collapsed
	}
	hdr.Children(func() {
		chev := iconChevronDown
		if *collapsed {
			chev = iconChevronRight
		}
		ui.Icon(c, chev).Width(13).Height(13).TextColor(pal.muted)
		ui.Text(c, title).FontSize(11).Bold().TextColor(pal.muted)
	})
	if *collapsed {
		return
	}
	for _, p := range list {
		p := p
		active := a.activePane == paneChat && p.Name == a.selected
		row := ui.Row(c.Key("peer-" + p.Name)).FillWidth().Padding(8, 10).Radius(9).Gap(9).AlignItems(ui.Center)
		if active {
			row.Background(pal.mainBg).Border(1, pal.primary.Alpha(0.45))
		} else if row.Hovered() {
			row.Background(pal.soft)
		}
		if row.Clicked() {
			a.selected = p.Name
			a.unread[p.Name] = 0
			a.activePane = paneChat
			a.needScrollBottom = true
			if a.showPeerDetail {
				a.loadPeerDetailAsync(p)
			}
		}
		row.Children(func() {
			ui.Box(c).Width(9).Height(9).Radius(5).Background(peerDotColor(p))
			ui.Column(c).Grow(1).Gap(2).Children(func() {
				ui.Text(c, p.Name).FontSize(13).Bold().TextColor(pal.text)
				ip, _ := p.PrimaryIP()
				ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
					ui.Text(c, ip.String()).FontSize(11).TextColor(pal.muted)
					if tag, col := peerSpeedTag(p, a.pingResults[p.Name]); tag != "" {
						ui.Text(c, "· "+tag).FontSize(10).Bold().TextColor(col)
					}
				})
			})
			if n := a.unread[p.Name]; n > 0 {
				ui.Box(c).Padding(2, 7).Radius(10).Background(pal.coral).Children(func() {
					ui.Textf(c, "%d", n).FontSize(11).Bold().TextColor(ui.Hex("#ffffff"))
				})
			}
		})
	}
}

func peerSpeedTag(p peerItem, ps pingState) (string, ui.Color) {
	if !p.Online {
		return p.OS, ui.Hex("#94a3b8")
	}
	if ps.Loading {
		return "测速中…", ui.Hex("#8A7B6E")
	}
	if ps.Done {
		if ps.Err != "" {
			return "超时", ui.Hex("#E85D4A")
		}
		ms := formatLatency(ps.Latency)
		if ps.Direct {
			return ms + " P2P", ui.Hex("#16a34a")
		}
		if ps.Relay != "" {
			return fmt.Sprintf("%s DERP(%s)", ms, ps.Relay), ui.Hex("#d97706")
		}
		return ms + " DERP", ui.Hex("#d97706")
	}
	if p.CurAddr != "" {
		return "P2P", ui.Hex("#16a34a")
	}
	if p.Relay != "" {
		return fmt.Sprintf("DERP(%s)", p.Relay), ui.Hex("#d97706")
	}
	return p.OS, ui.Hex("#8A7B6E")
}

func formatPingLong(ps pingState) string {
	if ps.Loading {
		return "测速中…"
	}
	if ps.Err != "" {
		return "测速超时"
	}
	ms := formatLatency(ps.Latency)
	if ps.Direct {
		if ps.Endpoint != "" {
			return fmt.Sprintf("P2P 直连 (%s) · %s", ps.Endpoint, ms)
		}
		return fmt.Sprintf("P2P 直连 · %s", ms)
	}
	if ps.Relay != "" {
		return fmt.Sprintf("DERP 中继 (%s) · %s", ps.Relay, ms)
	}
	return fmt.Sprintf("DERP 中继 · %s", ms)
}

func formatLatency(d time.Duration) string {
	if d < time.Millisecond {
		return "<1ms"
	}
	return fmt.Sprintf("%dms", d.Round(time.Millisecond).Milliseconds())
}

func singleLineSummary(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return s
}

// attachSelectCopyMenu auto-selects all text on right-click when nothing is
// selected, so the Copy action is immediately usable like WeChat.
func (a *desktopApp) attachSelectCopyMenu(txt ui.Element, fullText string, onOpen func()) {
	txt.ContextMenu(func(m *ui.Menu) {
		if onOpen != nil {
			onOpen()
		}
		start, end := txt.TextSelection()
		wasEmpty := start == end
		if wasEmpty {
			txt.SetTextSelection(0, len(fullText))
		}
		if m.Item("复制").Shortcut(ui.Cmd, ui.KeyC).Chosen() {
			toCopy := fullText
			if !wasEmpty {
				if parts := txt.SelectedTexts(); len(parts) > 0 {
					var sb strings.Builder
					for _, p := range parts {
						sb.WriteString(p.Text)
					}
					if sb.Len() > 0 {
						toCopy = sb.String()
					}
				}
			}
			mygo.Clipboard.WriteText(toCopy)
			a.statusText = "已复制到剪贴板"
		}
		m.Separator()
		if m.Item("全选").Shortcut(ui.Cmd, ui.KeyA).Chosen() {
			txt.SetTextSelection(0, len(fullText))
		}
	})
}
