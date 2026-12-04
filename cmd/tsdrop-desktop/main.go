package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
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

	"tsdrop/internal/events"
	"tsdrop/internal/peerapi"
	"tsdrop/internal/sender"
	"tsdrop/internal/tsclient"
)

var version = "0.2.0"

type peerItem struct {
	tsclient.Peer
	Ready bool
}

type transferState struct {
	ID       string
	Peer     string
	FileName string
	Sent     int64
	Total    int64
}

type desktopApp struct {
	// Configuration & backend services
	inbox   string
	port    int
	allow   string
	maxSize int64

	ts     tsclient.Client
	store  *peerapi.Store
	evLog  *events.Log
	snd    *sender.Client
	ctx    context.Context
	cancel context.CancelFunc

	// UI state (read/written on the main thread only)
	win        *mygo.Window
	tray       *mygo.Tray
	msgHandle  ui.Handle
	quitting   bool
	self       tsclient.Peer
	tsErr      string
	peers      []peerItem
	selected   string
	history    []events.Event
	unread     map[string]int
	transfers  []*transferState
	draft      string
	statusText string
	sendingMsg bool
	refreshing bool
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
	inboxFlag := flag.String("inbox", defaultInbox(), "directory to save received files and messages")
	portFlag := flag.Int("port", peerapi.DefaultPort, "TCP port to listen on Tailscale IPs")
	allowFlag := flag.String("allow", "", "comma-separated allowlist of peer names, tags, logins, or IPs")
	flag.Parse()

	absInbox, err := filepath.Abs(*inboxFlag)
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
	app := &desktopApp{
		inbox:      absInbox,
		port:       *portFlag,
		allow:      *allowFlag,
		maxSize:    20 << 30,
		store:      st,
		evLog:      evLog,
		snd:        sender.New(*portFlag),
		ctx:        ctx,
		cancel:     cancel,
		unread:     map[string]int{},
		statusText: "正在连接本机 Tailscale…",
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
		peerSrv := &peerapi.Server{
			TS:      ts,
			Store:   st,
			Events:  evLog,
			Allow:   peerapi.ParseAllowList(*allowFlag),
			Version: version,
		}
		go func() {
			_ = peerSrv.ListenAndServe(ctx, *portFlag)
		}()
	}

	mygo.App.SetName("tsdrop")
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) {
		app.quitting = true
		cancel()
	})
	mygo.App.WhenReady(app.onReady)

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func (a *desktopApp) onReady() {
	a.win = mygo.NewWindow(mygo.WindowOptions{
		Title:     "tsdrop",
		Width:     940,
		Height:    640,
		MinWidth:  720,
		MinHeight: 480,
		Content:   ui.View(a.view),
	})
	a.win.Center()

	// Closing the window hides it to the system tray so receiving stays active.
	a.win.OnClose(func(e *mygo.CloseEvent) {
		if !a.quitting {
			e.PreventDefault()
			a.win.Hide()
		}
	})

	a.setupTray()
	go a.watchEvents()
	go a.periodicRefresh()
}

func (a *desktopApp) setupTray() {
	tray, err := mygo.NewTray(mygo.TrayOptions{
		Icon:           trayIcon(),
		IconIsTemplate: true,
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

func (a *desktopApp) watchEvents() {
	ch, unsub := a.evLog.Subscribe()
	defer unsub()
	for {
		select {
		case <-a.ctx.Done():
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
	if ev.Dir == events.In {
		if ev.Peer != a.selected || !a.win.IsVisible() {
			a.unread[ev.Peer]++
		}
		summary := ev.Text
		if ev.Kind == events.KindFile {
			summary = fmt.Sprintf("收到文件：%s (%s)", ev.SavedAs, fmtBytes(ev.Size))
		}
		a.statusText = fmt.Sprintf("来自 %s：%s", ev.Peer, summary)
		n := mygo.NewNotification(mygo.NotificationOptions{
			Title: "tsdrop · " + ev.Peer,
			Body:  summary,
		})
		n.OnClick(func() {
			mygo.RunOnMain(func() {
				a.selected = ev.Peer
				a.unread[ev.Peer] = 0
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

func (a *desktopApp) sendMessage() {
	peer, ok := a.selectedPeer()
	text := strings.TrimSpace(a.draft)
	if !ok || text == "" || a.sendingMsg {
		return
	}
	a.sendingMsg = true
	a.statusText = "正在发送消息给 " + peer.Name + "…"
	a.invalidate()

	go func(target tsclient.Peer, body string) {
		_, err := a.snd.SendMessage(a.ctx, target, body)
		if err == nil {
			_, _ = a.evLog.Add(events.Event{
				Dir: events.Out, Kind: events.KindMessage,
				Peer: target.Name, PeerOS: target.OS, Text: body,
			})
		}
		mygo.RunOnMain(func() {
			a.sendingMsg = false
			if err != nil {
				a.statusText = "发送消息失败：" + err.Error()
			} else {
				a.draft = ""
				a.statusText = "已发送消息给 " + target.Name
			}
			a.invalidate()
		})
	}(peer.Peer, text)
}

func (a *desktopApp) pickAndSendFiles() {
	peer, ok := a.selectedPeer()
	if !ok {
		a.statusText = "请先在左侧选择一台目标设备"
		a.invalidate()
		return
	}
	go func(target tsclient.Peer) {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   a.win,
			Title:    "选择要发送给 " + target.Name + " 的文件",
			Multiple: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.sendFiles(target, paths)
	}(peer.Peer)
}

func (a *desktopApp) sendFiles(target tsclient.Peer, paths []string) {
	go func() {
		for _, p := range paths {
			st, err := os.Stat(p)
			if err != nil {
				mygo.RunOnMain(func() {
					a.statusText = fmt.Sprintf("无法读取 %s：%v", filepath.Base(p), err)
					a.invalidate()
				})
				continue
			}
			if st.IsDir() {
				mygo.RunOnMain(func() {
					a.statusText = fmt.Sprintf("暂不支持直接发送文件夹：%s", filepath.Base(p))
					a.invalidate()
				})
				continue
			}

			trID := events.NewID()
			name := filepath.Base(p)
			total := st.Size()
			mygo.RunOnMain(func() {
				a.transfers = append(a.transfers, &transferState{
					ID: trID, Peer: target.Name, FileName: name, Total: total,
				})
				a.statusText = fmt.Sprintf("正在发送 %s 给 %s…", name, target.Name)
				a.invalidate()
			})

			saved, err := a.snd.SendFile(a.ctx, target, p, func(sent, tot int64) {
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
			})

			if err == nil {
				_, _ = a.evLog.Add(events.Event{
					Dir: events.Out, Kind: events.KindFile,
					Peer: target.Name, PeerOS: target.OS,
					FileName: name, SavedAs: saved.Name, Size: saved.Size, SHA256: saved.SHA256,
				})
			}

			mygo.RunOnMain(func() {
				next := a.transfers[:0]
				for _, tr := range a.transfers {
					if tr.ID != trID {
						next = append(next, tr)
					}
				}
				a.transfers = next
				if err != nil {
					a.statusText = fmt.Sprintf("发送 %s 失败：%v", name, err)
				} else {
					a.statusText = fmt.Sprintf("已发送 %s (%s) 给 %s", name, fmtBytes(saved.Size), target.Name)
				}
				a.invalidate()
			})
		}
	}()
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

	t := c.Theme()
	sidebarBg := t.Surface
	if !t.Dark {
		sidebarBg = ui.Hex("#f2f4f8")
	}

	ui.Row(c).Fill().Background(t.Background).Children(func() {
		// Left sidebar
		ui.Column(c).Width(256).FillHeight().Background(sidebarBg).BorderEndWidth(1).BorderColor(t.Border).Children(func() {
			// Brand header
			ui.Column(c).Padding(14, 14, 10, 14).Gap(4).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					ui.Text(c, "tsdrop").FontSize(17).Bold()
					ui.Spacer(c)
					ui.Text(c, "v"+version).FontSize(11).TextColor(t.TextMuted)
				})
				selfLine := "正在连接 Tailscale…"
				if a.tsErr != "" {
					selfLine = "Tailscale 未就绪"
				} else if a.self.Name != "" {
					ip, _ := a.self.PrimaryIP()
					selfLine = fmt.Sprintf("%s · %s", a.self.Name, ip)
				}
				ui.Text(c, selfLine).FontSize(11).TextColor(t.TextMuted)
			})

			// Sidebar action buttons
			ui.Row(c).Padding(0, 12, 10, 12).Gap(8).Children(func() {
				refreshLbl := "刷新设备"
				if a.refreshing {
					refreshLbl = "刷新中…"
				}
				if ui.Button(c.Key("refresh"), refreshLbl).Grow(1).Disabled(a.refreshing).Clicked() {
					a.refreshPeersAsync()
				}
				if ui.Button(c.Key("inbox"), "收件箱").Grow(1).Clicked() {
					_ = mygo.Shell.OpenPath(a.inbox)
				}
			})

			ui.Divider(c)
			ui.Box(c).Padding(10, 14, 4, 14).Children(func() {
				ui.Text(c, "TAILNET 设备").FontSize(11).Bold().TextColor(t.TextMuted)
			})

			// Peer list
			ui.Scroll(c.Key("peers-scroll")).Grow(1).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Padding(4, 8, 8, 8).Gap(3).Children(func() {
					if len(a.peers) == 0 {
						ui.Box(c).Padding(16).Children(func() {
							ui.Text(c, "暂无其他设备").FontSize(12).TextColor(t.TextMuted)
						})
					}
					for _, p := range a.peers {
						p := p
						active := p.Name == a.selected
						row := ui.Row(c.Key("peer-" + p.Name)).FillWidth().Padding(9, 10).Radius(8).Gap(9).AlignItems(ui.Center)
						if active {
							row.Background(t.Background).Border(1, t.Border)
						} else if row.Hovered() {
							row.Background(t.SurfaceHover)
						}
						if row.Clicked() {
							a.selected = p.Name
							a.unread[p.Name] = 0
						}
						row.Children(func() {
							ui.Box(c).Width(9).Height(9).Radius(5).Background(peerDotColor(p))
							ui.Column(c).Grow(1).Gap(2).Children(func() {
								ui.Text(c, p.Name).FontSize(13).Bold()
								ip, _ := p.PrimaryIP()
								ui.Text(c, fmt.Sprintf("%s · %s", p.OS, ip)).FontSize(11).TextColor(t.TextMuted)
							})
							if n := a.unread[p.Name]; n > 0 {
								ui.Box(c).Padding(2, 7).Radius(10).Background(ui.Hex("#dc2626")).Children(func() {
									ui.Textf(c, "%d", n).FontSize(11).Bold().TextColor(ui.Hex("#ffffff"))
								})
							}
						})
					}
				})
			})

			ui.Divider(c)
			ui.Column(c).Padding(8, 12).Gap(4).Children(func() {
				ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
					legendDot(c, ui.Hex("#16a34a"), "就绪", t.TextMuted)
					legendDot(c, ui.Hex("#d97706"), "未装", t.TextMuted)
					legendDot(c, ui.Hex("#94a3b8"), "离线", t.TextMuted)
				})
				ui.Text(c, a.inbox).FontSize(10).TextColor(t.TextMuted)
			})
		})

		// Right main pane
		ui.Column(c).Grow(1).FillHeight().Children(func() {
			peer, hasPeer := a.selectedPeer()

			// Header
			ui.Row(c).FillWidth().Padding(14, 18).AlignItems(ui.Center).Gap(10).Children(func() {
				ui.Column(c).Grow(1).Gap(2).Children(func() {
					if hasPeer {
						ui.Text(c, peer.Name).FontSize(16).Bold()
						ip, _ := peer.PrimaryIP()
						ui.Text(c, fmt.Sprintf("%s · %s · %s", peer.OS, ip, peer.DNSName)).FontSize(11).TextColor(t.TextMuted)
					} else {
						ui.Text(c, "请选择左侧设备").FontSize(16).Bold()
						ui.Text(c, "同一 Tailnet 内点对点加密传输文件与消息").FontSize(11).TextColor(t.TextMuted)
					}
				})
				if hasPeer {
					lbl, col := peerBadge(peer)
					ui.Box(c).Padding(4, 10).Radius(12).Background(col.Alpha(0.15)).Children(func() {
						ui.Text(c, lbl).FontSize(11).Bold().TextColor(col)
					})
				}
			})
			ui.Divider(c)

			// Timeline
			ui.Scroll(c.Key("timeline-" + a.selected)).Grow(1).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Padding(16, 18).Gap(10).Children(func() {
					if !hasPeer {
						ui.Box(c).FillWidth().Padding(40, 16).Center().Children(func() {
							ui.Text(c, "从左侧选择一台设备，即可发送文字消息或拖拽文件。").TextColor(t.TextMuted)
						})
						return
					}
					count := 0
					for _, ev := range a.history {
						if ev.Peer != peer.Name {
							continue
						}
						count++
						a.renderEventBubble(c, ev, t)
					}
					if count == 0 {
						ui.Box(c).FillWidth().Padding(40, 16).Center().Children(func() {
							ui.Textf(c, "暂无与 %s 的收发记录", peer.Name).TextColor(t.TextMuted)
						})
					}
				})
			})

			// Active file transfers
			if len(a.transfers) > 0 {
				ui.Divider(c)
				ui.Column(c).FillWidth().Padding(8, 18).Gap(6).Background(sidebarBg).Children(func() {
					for _, tr := range a.transfers {
						pct := 0.0
						if tr.Total > 0 {
							pct = float64(tr.Sent) / float64(tr.Total)
						}
						ui.Column(c).FillWidth().Gap(4).Children(func() {
							ui.Row(c).FillWidth().Children(func() {
								ui.Textf(c, "发送给 %s：%s", tr.Peer, tr.FileName).FontSize(12)
								ui.Spacer(c)
								ui.Textf(c, "%s / %s (%.0f%%)", fmtBytes(tr.Sent), fmtBytes(tr.Total), pct*100).FontSize(11).TextColor(t.TextMuted)
							})
							ui.Progress(c.Key("prog-"+tr.ID), pct).FillWidth()
						})
					}
				})
			}

			ui.Divider(c)

			// Composer (Drop zone + Message input)
			ui.Column(c).FillWidth().Padding(12, 18, 10, 18).Gap(10).Children(func() {
				dropOpts := transfer.DropOptions{
					Formats:    []transfer.Format{transfer.FileList},
					Operations: transfer.Copy,
				}
				zone := ui.Row(c.Key("dropzone")).FillWidth().Padding(10, 14).Radius(8).Border(1.5, t.Border).AlignItems(ui.Center).Gap(10)
				if _, over := ui.DataDragOver(zone, dropOpts); over {
					zone.Border(2, t.Accent).Background(t.Accent.Alpha(0.1))
				}
				zone.Children(func() {
					ui.Text(c, "将文件拖拽到这里直接发送，或点击右侧选择文件").FontSize(12).TextColor(t.TextMuted).Grow(1)
					if ui.Button(c.Key("pick-file"), "选择文件").Disabled(!hasPeer).Clicked() {
						a.pickAndSendFiles()
					}
				})
				if drop, ok := ui.DropData(zone, dropOpts); ok {
					if paths, err := drop.Data.Files(); err == nil && len(paths) > 0 {
						if hasPeer {
							a.sendFiles(peer.Peer, paths)
						} else {
							a.statusText = "请先选择一台目标设备再拖拽文件"
						}
					}
				}

				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					inp := ui.TextInput(c.Key("msg-input"), &a.draft).
						Grow(1).
						Bind(&a.msgHandle).
						Disabled(!hasPeer).
						Placeholder("输入消息…（回车发送）")
					if inp.Submitted() {
						a.sendMessage()
					}
					if ui.PrimaryButton(c.Key("send-btn"), "发送").
						Width(76).
						Disabled(!hasPeer || strings.TrimSpace(a.draft) == "" || a.sendingMsg).
						Clicked() {
						a.sendMessage()
					}
				})
			})

			// Footer status bar
			ui.Row(c).FillWidth().Padding(5, 18, 8, 18).Background(sidebarBg).Children(func() {
				ui.Text(c, a.statusText).FontSize(11).TextColor(t.TextMuted).Grow(1)
				ui.Text(c, "关闭窗口将隐藏到托盘").FontSize(11).TextColor(t.TextMuted)
			})
		})
	})
}

func (a *desktopApp) renderEventBubble(c *ui.Context, ev events.Event, t *ui.Theme) {
	isOut := ev.Dir == events.Out
	align := ui.Start
	bg := t.Surface
	fg := t.Text
	metaColor := t.TextMuted
	if isOut {
		align = ui.End
		bg = t.Accent
		fg = t.AccentText
		metaColor = t.AccentText.Alpha(0.8)
	}

	ui.Column(c.Key("ev-" + ev.ID)).FillWidth().AlignItems(align).Gap(3).Children(func() {
		bubble := ui.Column(c.Key("bub-" + ev.ID)).
			MaxWidthPercent(74).
			Padding(10, 14).
			Radius(10).
			Background(bg).
			Gap(4)
		if !isOut {
			bubble.Border(1, t.Border)
		}

		if ev.Kind == events.KindFile {
			name := ev.SavedAs
			if name == "" {
				name = ev.FileName
			}
			bubble.Children(func() {
				ui.Text(c, "📄 "+name).FontSize(13).Bold().TextColor(fg).Wrap()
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
		} else {
			bubble.Children(func() {
				ui.Text(c, ev.Text).FontSize(13).TextColor(fg).Wrap()
			})
			if bubble.Clicked() {
				mygo.Clipboard.WriteText(ev.Text)
				a.statusText = "已复制消息到剪贴板"
			}
		}

		ui.Text(c, ev.Time.Local().Format("15:04:05")).FontSize(10).TextColor(t.TextMuted)
	})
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

// trayIcon draws a crisp arrow-drop icon: monochrome black on macOS for
// template tinting, Tailscale-style blue on Windows/Linux.
func trayIcon() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	ink := color.NRGBA{R: 37, G: 99, B: 235, A: 255}
	if runtime.GOOS == "darwin" {
		ink = color.NRGBA{A: 255}
	}
	for _, r := range []image.Rectangle{
		image.Rect(14, 4, 18, 20),  // vertical shaft
		image.Rect(9, 14, 23, 18),  // arrow shoulders
		image.Rect(11, 18, 21, 21), // arrow head mid
		image.Rect(14, 21, 18, 24), // arrow tip
		image.Rect(5, 25, 27, 28),  // tray base
	} {
		draw.Draw(img, r, image.NewUniform(ink), image.Point{}, draw.Src)
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}
