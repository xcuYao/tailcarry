package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"tailcarry/internal/fileshare"
	"tailcarry/internal/tsclient"
)

func (a *desktopApp) runNetcheckAsync() {
	if a.ts == nil || a.netcheckRunning {
		return
	}
	a.netcheckRunning = true
	a.netcheckErr = ""
	a.statusText = "正在进行 Tailscale 网络体检（Netcheck）…"
	a.invalidate()

	go func() {
		rep, err := a.ts.Netcheck(a.ctx)
		mygo.RunOnMain(func() {
			a.netcheckRunning = false
			if err != nil {
				a.netcheckErr = err.Error()
				a.statusText = "网络体检失败：" + err.Error()
			} else {
				a.netcheckReport = &rep
				a.statusText = fmt.Sprintf("网络体检完成 · 首选 DERP: %s", rep.NearestDERP)
				a.resolveGlobeAsync(rep)
			}
			a.invalidate()
		})
	}()
}

func (a *desktopApp) refreshServeAsync() {
	if a.ts == nil || a.serveBusy {
		return
	}
	a.serveBusy = true
	a.invalidate()
	go func() {
		entries, err := a.ts.ServeStatus(a.ctx)
		mygo.RunOnMain(func() {
			a.serveBusy = false
			if err != nil {
				a.statusText = "获取共享状态失败：" + err.Error()
			} else {
				a.serveEntries = entries
			}
			a.invalidate()
		})
	}()
}

func (a *desktopApp) startServeAsync() {
	if a.ts == nil || a.serveBusy {
		return
	}
	target := strings.TrimSpace(a.serveTarget)
	if target == "" {
		a.serveErr = "请输入本地端口号（如 3000）或选择文件夹"
		a.statusText = a.serveErr
		a.invalidate()
		return
	}
	port := 80
	if a.serveUseHTTPS {
		port = 443
	}
	if p := strings.TrimSpace(a.servePort); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			a.serveErr = "对外端口无效（请输入 1-65535）"
			a.statusText = a.serveErr
			a.invalidate()
			return
		}
		port = n
	}

	a.serveBusy = true
	a.serveErr = ""
	useHTTPS := a.serveUseHTTPS
	a.statusText = fmt.Sprintf("正在开启 Tailscale Serve (%s)…", target)
	a.invalidate()

	go func() {
		serveArg := target
		var localSrv *http.Server
		var localURL string

		// If target is a local directory, serve it via an embedded 127.0.0.1
		// HTTP file server so it works even with sandboxed macOS Tailscale.app.
		if st, err := os.Stat(target); err == nil && st.IsDir() {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				mygo.RunOnMain(func() {
					a.serveBusy = false
					a.serveErr = "启动本地文件服务失败：" + err.Error()
					a.statusText = a.serveErr
					a.invalidate()
				})
				return
			}
			localSrv = &http.Server{
				Handler:           fileshare.NewHandler(target),
				ReadHeaderTimeout: 15 * time.Second,
			}
			localURL = "http://" + ln.Addr().String()
			serveArg = localURL
			go func() { _ = localSrv.Serve(ln) }()
		}

		err := a.ts.ServeStart(a.ctx, serveArg, port, useHTTPS)
		if err != nil && localSrv != nil {
			_ = localSrv.Close()
		}
		var entries []tsclient.ServeEntry
		if err == nil {
			entries, _ = a.ts.ServeStatus(a.ctx)
		}
		mygo.RunOnMain(func() {
			a.serveBusy = false
			if err != nil {
				a.serveErr = err.Error()
				a.statusText = "开启共享失败：" + singleLineSummary(err.Error(), 60)
			} else {
				if localSrv != nil {
					a.localServeMu.Lock()
					a.localServers[localURL] = localFileSrv{srv: localSrv, dir: target}
					a.localServeMu.Unlock()
				}
				a.serveErr = ""
				a.serveEntries = entries
				a.serveTarget = ""
				if useHTTPS {
					a.statusText = "已开启内网 HTTPS 服务共享"
				} else {
					a.statusText = "已开启内网 HTTP 服务共享"
				}
			}
			a.invalidate()
		})
	}()
}

func (a *desktopApp) stopAllLocalFileServers() {
	a.localServeMu.Lock()
	for k, v := range a.localServers {
		_ = v.srv.Close()
		delete(a.localServers, k)
	}
	a.localServeMu.Unlock()
}

func (a *desktopApp) resetServeAsync() {
	if a.ts == nil || a.serveBusy {
		return
	}
	a.serveBusy = true
	a.serveErr = ""
	a.statusText = "正在停止全部 Tailscale Serve 共享…"
	a.invalidate()
	go func() {
		a.stopAllLocalFileServers()
		err := a.ts.ServeReset(a.ctx)
		mygo.RunOnMain(func() {
			a.serveBusy = false
			if err != nil {
				a.serveErr = err.Error()
				a.statusText = "停止共享失败：" + singleLineSummary(err.Error(), 60)
			} else {
				a.serveEntries = nil
				a.statusText = "已停止全部本地服务共享"
			}
			a.invalidate()
		})
	}()
}

func (a *desktopApp) pickServeDir() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:    a.win,
			Title:     "选择要共享给 Tailnet 的文件夹",
			Directory: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		mygo.RunOnMain(func() {
			a.serveTarget = paths[0]
			a.invalidate()
		})
	}()
}

func (a *desktopApp) loadPeerDetailAsync(p peerItem) {
	if a.ts == nil {
		return
	}
	ip, ok := p.PrimaryIP()
	if !ok {
		return
	}
	a.detailLoading = true
	a.invalidate()
	go func(name string) {
		det, err := a.ts.WhoIsDetail(a.ctx, ip)
		mygo.RunOnMain(func() {
			a.detailLoading = false
			if err != nil {
				a.statusText = "获取节点详情失败：" + err.Error()
			} else {
				a.peerDetails[name] = det
			}
			a.invalidate()
		})
	}(p.Name)
}

func (a *desktopApp) openPeerSSH(p peerItem) {
	ip, ok := p.PrimaryIP()
	target := p.Name
	if ok {
		target = ip.String()
	}
	if user := strings.TrimSpace(a.sshUsers[p.Name]); user != "" {
		target = user + "@" + target
	}
	if err := launchSSHTerminal(target); err != nil {
		a.statusText = "启动 SSH 终端失败：" + err.Error()
	} else {
		a.statusText = "已唤起系统终端连接 SSH：" + target
	}
	a.invalidate()
}

func (a *desktopApp) renderToolsPane(c *ui.Context, pal brandPalette) {
	ui.Column(c).Grow(1).MinWidth(0).FillHeight().Clip().Background(pal.mainBg).Children(func() {
		// Header with Back + Tabs
		ui.Row(c).FillWidth().MinWidth(0).Padding(14, 20).AlignItems(ui.Center).Gap(12).Children(func() {
			a.renderIconButton(c, "tools-back", iconArrowLeft, "返回聊天", false, false, false, pal, func() {
				a.activePane = paneChat
			})
			ui.Text(c, "Tailscale 工具箱").FontSize(16).Bold().TextColor(pal.text)
			ui.Spacer(c)

			// Tab switcher
			ui.Row(c).Padding(3).Radius(10).Background(pal.cardBg).Border(1, pal.border).Gap(3).Children(func() {
				a.renderToolTab(c, "tab-netcheck", iconActivity, "网络体检", a.toolsTab == 0, pal, func() {
					a.toolsTab = 0
					if a.netcheckReport == nil && !a.netcheckRunning {
						a.runNetcheckAsync()
					}
				})
				a.renderToolTab(c, "tab-serve", iconGlobe, "服务共享", a.toolsTab == 1, pal, func() {
					a.toolsTab = 1
					a.refreshServeAsync()
				})
			})
		})
		ui.Divider(c)

		ui.Scroll(c.Key("tools-scroll")).Grow(1).MinWidth(0).FillWidth().Children(func() {
			ui.Column(c).FillWidth().MinWidth(0).Padding(18, 22).Gap(16).Children(func() {
				if a.toolsTab == 0 {
					a.renderNetcheckTab(c, pal)
				} else {
					a.renderServeTab(c, pal)
				}
			})
		})

		// Footer status bar
		ui.Row(c).FillWidth().MinWidth(0).Padding(5, 18, 8, 18).Gap(12).AlignItems(ui.Center).Background(pal.sidebarBg).Children(func() {
			ui.Text(c, singleLineSummary(a.statusText, 80)).FontSize(11).TextColor(pal.muted).Grow(1).MinWidth(0).SingleLine().MaxLines(1)
			ui.Text(c, "Tailscale CLI Toolbox").FontSize(11).TextColor(pal.muted).Shrink(0)
		})
	})
}

func (a *desktopApp) renderToolTab(c *ui.Context, key string, ic *ui.SVG, label string, active bool, pal brandPalette, onClick func()) {
	tab := ui.Row(c.Key(key)).Padding(5, 12).Radius(7).Gap(5).AlignItems(ui.Center)
	fg := pal.muted
	if active {
		tab.Background(pal.primary)
		fg = pal.primaryText
	} else if tab.Hovered() {
		tab.Background(pal.soft)
		fg = pal.text
	}
	if tab.Clicked() && !active {
		onClick()
	}
	tab.Children(func() {
		ui.Icon(c, ic).Width(13).Height(13).TextColor(fg)
		ui.Text(c, label).FontSize(12).Bold().TextColor(fg)
	})
}

func (a *desktopApp) renderNetcheckTab(c *ui.Context, pal brandPalette) {
	if a.netcheckErr != "" {
		ui.Box(c).FillWidth().Padding(12, 14).Radius(10).Background(pal.coral.Alpha(0.12)).Border(1, pal.coral.Alpha(0.35)).Children(func() {
			ui.Text(c, "体检出错："+a.netcheckErr).FontSize(12).TextColor(pal.coral).Wrap()
		})
	}

	rep := a.netcheckReport
	if rep == nil {
		ui.Row(c).FillWidth().MinWidth(0).Padding(16, 18).Radius(14).Border(1, pal.border).Background(pal.cardBg).AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
				ui.Text(c, "本机网络与 NAT 穿透体检").FontSize(14).Bold().TextColor(pal.text)
				ui.Text(c, "检测 UDP 连通性、NAT 类型以及到全球 DERP 中继机房的实时延迟。").FontSize(12).TextColor(pal.muted).Wrap()
			})
			lbl := "开始体检"
			if a.netcheckRunning {
				lbl = "检测中…"
			}
			a.renderPillButton(c, "btn-netcheck-init", iconActivity, lbl, true, a.netcheckRunning, pal, a.runNetcheckAsync)
		})
		return
	}

	// 1. Hero: 3D Interactive DERP Topology Globe right at the top
	a.renderGlobeCard(c, pal)

	// 2. Compact 1-row Diagnosis Summary Strip (4 metric tiles)
	udpStr, udpCol := "不可用", pal.coral
	if rep.UDP {
		udpStr, udpCol = "正常 (可打洞)", ui.Hex("#16a34a")
	}
	natStr, natCol := "锥形 NAT", ui.Hex("#16a34a")
	if rep.MappingVariesByDestIP {
		natStr, natCol = "对称型 NAT", ui.Hex("#d97706")
	}
	ipv4Short := strings.TrimPrefix(strings.TrimSpace(rep.IPv4), "yes, ")
	if ipv4Short == "" {
		ipv4Short = "-"
	}
	ui.Row(c).FillWidth().MinWidth(0).Gap(10).Children(func() {
		a.renderStatChip(c, "stat-udp", "UDP 连通性", udpStr, "", udpCol, pal)
		a.renderStatChip(c, "stat-nat", "NAT 类型", natStr, "", natCol, pal)
		a.renderStatChip(c, "stat-derp", "首选 DERP", rep.NearestDERP, "", pal.primary, pal)
		a.renderStatChip(c, "stat-ip", "公网 IPv4", ipv4Short, "IPv6: "+rep.IPv6, pal.text, pal)
	})

	// 3. DERP latency bars (clickable to focus the 3D globe on any relay)
	ui.Column(c).FillWidth().MinWidth(0).Padding(16, 18).Radius(14).Border(1, pal.border).Background(pal.cardBg).Gap(6).Children(func() {
		ui.Textf(c, "DERP 中继延迟排行 (%d 个节点 · 点击聚焦地球)", len(rep.Regions)).FontSize(13).Bold().TextColor(pal.text)
		for _, r := range rep.Regions {
			r := r
			isSel := a.globe.selectedCode != "" && strings.EqualFold(a.globe.selectedCode, r.Code)
			row := ui.Row(c.Key("derp-"+r.Code)).FillWidth().MinWidth(0).Padding(4, 6).Radius(7).AlignItems(ui.Center).Gap(10)
			if isSel {
				row.Background(pal.soft)
			} else if row.Hovered() && r.Latency > 0 {
				row.Background(pal.soft.Alpha(0.6))
			}
			if row.Clicked() && r.Latency > 0 {
				for _, gn := range a.globe.nodes {
					if strings.EqualFold(gn.Code, r.Code) {
						a.focusGlobeOn(gn.Coord.Lat, gn.Coord.Lon, gn.Code)
						break
					}
				}
			}
			row.Children(func() {
				ui.Textf(c, "%s (%s)", r.Name, r.Code).Width(170).FontSize(12).TextColor(pal.text).SingleLine().MaxLines(1)
				if r.Latency == 0 {
					ui.Text(c, "不可达").FontSize(11).TextColor(pal.muted)
					return
				}
				ms := float64(r.Latency.Microseconds()) / 1000.0
				pct := ms / 350.0
				if pct > 1 {
					pct = 1
				}
				if pct < 0.04 {
					pct = 0.04
				}
				barCol := ui.Hex("#16a34a")
				if ms > 180 {
					barCol = pal.coral
				} else if ms > 80 {
					barCol = ui.Hex("#d97706")
				}
				ui.Box(c).Grow(1).MinWidth(0).Height(7).Radius(4).Background(pal.border).Children(func() {
					ui.Box(c).WidthPercent(float32(pct * 100)).Height(7).Radius(4).Background(barCol)
				})
				ui.Textf(c, "%.1f ms", ms).Width(62).FontSize(11).Bold().TextColor(barCol)
			})
		}
	})
}

func (a *desktopApp) renderStatChip(c *ui.Context, key, label, val, tip string, valCol ui.Color, pal brandPalette) {
	if val == "" {
		val = "-"
	}
	chip := ui.Column(c.Key(key)).Grow(1).MinWidth(0).Padding(10, 12).Radius(12).
		Border(1, pal.border).Background(pal.cardBg).Gap(3)
	if tip != "" {
		chip.Tooltip(tip)
	}
	chip.Children(func() {
		ui.Text(c, label).FontSize(10.5).TextColor(pal.muted).SingleLine().MaxLines(1)
		t := ui.Text(c.Key(key+"-v"), val).FontSize(12).Bold().TextColor(valCol).SingleLine().MaxLines(1).Selectable()
		a.attachSelectCopyMenu(t, val, nil)
	})
}

func (a *desktopApp) renderKVRow(c *ui.Context, k, v string, valCol ui.Color, pal brandPalette) {
	if v == "" {
		v = "-"
	}
	ui.Row(c).FillWidth().MinWidth(0).Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Text(c, k).Width(96).FontSize(12).TextColor(pal.muted)
		t := ui.Text(c.Key("kv-"+k), v).Grow(1).MinWidth(0).FontSize(12).Bold().TextColor(valCol).Wrap().Selectable()
		a.attachSelectCopyMenu(t, v, nil)
	})
}

func (a *desktopApp) renderServeTab(c *ui.Context, pal brandPalette) {
	// Create new serve card
	ui.Column(c).FillWidth().MinWidth(0).Padding(16, 18).Radius(14).Border(1, pal.border).Background(pal.cardBg).Gap(12).Children(func() {
		ui.Column(c).Gap(3).Children(func() {
			ui.Text(c, "一键内网服务共享 (tailscale serve)").FontSize(14).Bold().TextColor(pal.text)
			ui.Text(c, "把本机端口（如 3000）或本地文件夹分享给同一 tailnet 内的设备。默认走 HTTP（底层 WireGuard 已加密，免证书秒开）。").FontSize(12).TextColor(pal.muted).Wrap()
		})

		ui.Row(c).FillWidth().MinWidth(0).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("serve-target"), &a.serveTarget).
				Grow(1).MinWidth(0).
				Placeholder("本地端口（如 3000）、URL 或文件夹路径…")
			portPh := "端口 80"
			if a.serveUseHTTPS {
				portPh = "端口 443"
			}
			ui.TextInput(c.Key("serve-port"), &a.servePort).
				Width(82).
				Placeholder(portPh)
			// Protocol toggle: HTTP (default) / HTTPS
			ui.Row(c).Padding(2).Radius(8).Background(pal.mainBg).Border(1, pal.border).Gap(2).Children(func() {
				a.renderToolTab(c, "proto-http", iconGlobe, "HTTP", !a.serveUseHTTPS, pal, func() {
					a.serveUseHTTPS = false
				})
				a.renderToolTab(c, "proto-https", iconGlobe, "HTTPS", a.serveUseHTTPS, pal, func() {
					a.serveUseHTTPS = true
				})
			})
			a.renderPillButton(c, "serve-pick-dir", iconFolder, "选目录", false, a.serveBusy, pal, a.pickServeDir)
		})

		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			lbl := "开启内网共享"
			if a.serveBusy {
				lbl = "处理中…"
			}
			a.renderPillButton(c, "serve-start", iconGlobe, lbl, true, a.serveBusy || strings.TrimSpace(a.serveTarget) == "", pal, a.startServeAsync)
			a.renderIconButton(c, "serve-refresh", iconRefresh, "刷新共享列表", false, a.serveBusy, false, pal, a.refreshServeAsync)
			if len(a.serveEntries) > 0 {
				a.renderPillButton(c, "serve-reset", iconTrash, "全部停止", false, a.serveBusy, pal, a.resetServeAsync)
			}
		})
	})

	if a.serveErr != "" {
		ui.Box(c).FillWidth().Padding(12, 14).Radius(10).Background(pal.coral.Alpha(0.12)).Border(1, pal.coral.Alpha(0.35)).Children(func() {
			ui.Text(c, "操作失败："+a.serveErr).FontSize(12).TextColor(pal.coral).Wrap()
		})
	}

	// Active serves list
	ui.Column(c).FillWidth().MinWidth(0).Padding(16, 18).Radius(14).Border(1, pal.border).Background(pal.cardBg).Gap(10).Children(func() {
		ui.Textf(c, "运行中的共享服务 (%d)", len(a.serveEntries)).FontSize(13).Bold().TextColor(pal.text)
		if len(a.serveEntries) == 0 {
			ui.Text(c, "当前没有运行中的 tailscale serve 规则。").FontSize(12).TextColor(pal.muted)
			return
		}
		for i, ent := range a.serveEntries {
			ent := ent
			if i > 0 {
				ui.Divider(c)
			}
			ui.Row(c.Key("serve-ent-"+ent.URL)).FillWidth().MinWidth(0).Padding(6, 4).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
					urlTxt := ui.Text(c.Key("surl-"+ent.URL), ent.URL).FontSize(13).Bold().TextColor(pal.primary).Wrap().Selectable()
					a.attachSelectCopyMenu(urlTxt, ent.URL, nil)
					scope := "Tailnet 内网"
					if ent.Funnel {
						scope = "公网 Funnel"
					}
					displayTarget := ent.Target
					a.localServeMu.Lock()
					if lf, ok := a.localServers[ent.Target]; ok {
						displayTarget = lf.dir + " (内置文件服务)"
					}
					a.localServeMu.Unlock()
					ui.Textf(c, "目标: %s · %s", displayTarget, scope).FontSize(11).TextColor(pal.muted).Wrap()
				})
				a.renderIconButton(c, "copy-"+ent.URL, iconCopy, "复制链接", false, false, false, pal, func() {
					mygo.Clipboard.WriteText(ent.URL)
					a.statusText = "已复制链接：" + ent.URL
				})
				a.renderIconButton(c, "open-"+ent.URL, iconExternalLink, "在浏览器中打开", false, false, false, pal, func() {
					_ = mygo.Shell.OpenExternal(ent.URL)
				})
			})
		}
	})
}

func (a *desktopApp) renderPeerDetailDrawer(c *ui.Context, peer peerItem, pal brandPalette) {
	det, hasDet := a.peerDetails[peer.Name]
	ui.Column(c.Key("peer-detail-"+peer.Name)).FillWidth().MinWidth(0).Padding(12, 18).Background(pal.cardBg).Gap(6).Children(func() {
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, "节点深度详情 (WhoIs)").FontSize(12).Bold().TextColor(pal.text)
			if a.detailLoading {
				ui.Text(c, "加载中…").FontSize(11).TextColor(pal.muted)
			}
			ui.Spacer(c)
			if peer.Online && !strings.EqualFold(peer.OS, "windows") {
				user := a.sshUsers[peer.Name]
				ui.Text(c, "SSH 用户:").FontSize(11).TextColor(pal.muted)
				if ui.TextInput(c.Key("ssh-user-"+peer.Name), &user).Width(96).Placeholder("默认当前用户").Changed() {
					a.setSSHUser(peer.Name, user)
				}
			}
		})
		ips := make([]string, len(peer.IPs))
		for i, ip := range peer.IPs {
			ips[i] = ip.String()
		}
		a.renderKVRow(c, "MagicDNS", peer.DNSName, pal.text, pal)
		a.renderKVRow(c, "Tailscale IP", strings.Join(ips, "  /  "), pal.text, pal)
		owner := peer.Login
		if len(peer.Tags) > 0 {
			owner = strings.Join(peer.Tags, ", ")
		}
		a.renderKVRow(c, "归属 / 标签", owner, pal.text, pal)
		if hasDet {
			if len(det.Endpoints) > 0 {
				ep := det.Endpoints
				if len(ep) > 3 {
					ep = ep[:3]
				}
				a.renderKVRow(c, "打洞地址", strings.Join(ep, ", "), pal.muted, pal)
			}
			if det.TxBytes > 0 || det.RxBytes > 0 {
				a.renderKVRow(c, "流量统计", fmt.Sprintf("↑ %s   ↓ %s", fmtBytes(det.TxBytes), fmtBytes(det.RxBytes)), pal.muted, pal)
			}
		}
	})
	ui.Divider(c)
}

func formatTimeShort(iso string) string {
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil || t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04:05")
}
