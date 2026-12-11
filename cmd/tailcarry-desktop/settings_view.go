package main

import (
	"fmt"
	"path/filepath"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"tailcarry/internal/config"
	"tailcarry/internal/events"
	"tailcarry/internal/peerapi"
)

const (
	githubRepoURL     = "https://github.com/xcuYao/tailcarry"
	githubReleasesURL = "https://github.com/xcuYao/tailcarry/releases"
	githubIssuesURL   = "https://github.com/xcuYao/tailcarry/issues"
)

func (a *desktopApp) pickInboxDirectory() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:            a.win,
			Title:             "选择默认收件箱目录",
			DefaultPath:       a.inbox,
			Directory:         true,
			CreateDirectories: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		mygo.RunOnMain(func() {
			a.applyNewInbox(paths[0], true)
		})
	}()
}

func (a *desktopApp) resetInboxDirectory() {
	a.applyNewInbox(defaultInbox(), false)
}

func (a *desktopApp) applyNewInbox(dir string, saveCustom bool) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		a.statusText = "无效的目录路径：" + err.Error()
		a.invalidate()
		return
	}
	st, err := peerapi.NewStore(abs, a.maxSize)
	if err != nil {
		a.statusText = "初始化新收件箱失败：" + err.Error()
		a.invalidate()
		return
	}
	evLog, err := events.Open(abs)
	if err != nil {
		a.statusText = "初始化事件日志失败：" + err.Error()
		a.invalidate()
		return
	}

	cfg := config.Config{SSHUsers: a.sshUsers}
	if saveCustom {
		cfg.Inbox = abs
	}
	if err := config.Save(cfg); err != nil {
		a.statusText = "保存配置失败：" + err.Error()
		a.invalidate()
		return
	}

	// Switch backend server and event watcher cleanly without restart.
	if a.stopWatch != nil {
		a.stopWatch()
	}
	a.inbox = abs
	a.store = st
	a.evLog = evLog
	if a.peerSrv != nil {
		a.peerSrv.SetInbox(st, evLog)
	}
	if items, err := evLog.Recent("", 300); err == nil {
		a.history = items
	} else {
		a.history = nil
	}
	a.startEventWatcher()
	a.needScrollBottom = true
	a.statusText = "收件箱路径已更新为：" + abs
	a.invalidate()
}

func (a *desktopApp) renderSettingsPane(c *ui.Context, pal brandPalette) {
	ui.Column(c).Grow(1).MinWidth(0).FillHeight().Clip().Background(pal.mainBg).Children(func() {
		// Header
		ui.Row(c).FillWidth().Padding(14, 20).AlignItems(ui.Center).Gap(10).Children(func() {
			a.renderIconButton(c, "settings-back", iconArrowLeft, "返回聊天", false, false, false, pal, func() {
				a.activePane = paneChat
			})
			ui.Text(c, "设置").FontSize(16).Bold().TextColor(pal.text)
		})
		ui.Divider(c)

		// Settings body
		ui.Scroll(c.Key("settings-scroll")).Grow(1).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Padding(20, 24).Gap(16).Children(func() {
				// Card 1: Inbox path
				ui.Column(c).FillWidth().Padding(16, 18).Radius(14).Border(1, pal.border).Background(pal.cardBg).Gap(12).Children(func() {
					ui.Column(c).Gap(3).Children(func() {
						ui.Text(c, "默认收件箱路径").FontSize(14).Bold().TextColor(pal.text)
						ui.Text(c, "其他设备发来的文件和消息日志（messages.log）将保存到此目录，修改后立即生效。").FontSize(12).TextColor(pal.muted).Wrap()
					})

					ui.Box(c).FillWidth().Padding(10, 12).Radius(8).Border(1, pal.border).Background(pal.mainBg).Children(func() {
						ui.Text(c.Key("cfg-inbox-path"), a.inbox).FontSize(12).TextColor(pal.text).Wrap().Selectable()
					})

					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						a.renderPillButton(c, "cfg-pick-inbox", iconFolder, "更改目录", true, false, pal, a.pickInboxDirectory)
						a.renderPillButton(c, "cfg-open-inbox", iconExternalLink, "打开目录", false, false, pal, func() {
							_ = mygo.Shell.OpenPath(a.inbox)
						})
						a.renderPillButton(c, "cfg-reset-inbox", iconRefresh, "恢复默认", false, a.inbox == defaultInbox(), pal, a.resetInboxDirectory)
					})
				})

				// Card 2: Version & Updater
				ui.Column(c).FillWidth().Padding(16, 18).Radius(14).Border(1, pal.border).Background(pal.cardBg).Gap(12).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(12).Children(func() {
						if bmp := a.logoBitmapFor(c.Theme().Dark); bmp != nil {
							ui.Image(c, bmp).Width(44).Height(44).Radius(10)
						}
						ui.Column(c).Grow(1).Gap(3).Children(func() {
							ui.Textf(c, "TailCarry  v%s", version).FontSize(15).Bold().TextColor(pal.text)
							verDesc := "基于本机 Tailscale 的点对点文件与消息互传工具"
							if a.availableUpdate != nil {
								verDesc = fmt.Sprintf("发现新版本 %s，可一键下载并自动替换重启", a.availableUpdate.TagName)
							}
							ui.Text(c, verDesc).FontSize(12).TextColor(pal.muted).Wrap()
						})
					})

					if a.updating {
						ui.Column(c).FillWidth().Gap(4).Children(func() {
							ui.Textf(c, "正在下载更新… %.0f%%", a.updateProgress*100).FontSize(12).TextColor(pal.primary)
							ui.Progress(c.Key("cfg-upd-prog"), a.updateProgress).FillWidth()
						})
					}

					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						checkLbl := "检查更新"
						if a.checkingUpdate {
							checkLbl = "检查中…"
						}
						a.renderPillButton(c, "cfg-check-upd", iconRefresh, checkLbl, false, a.checkingUpdate || a.updating, pal, func() {
							a.checkUpdateAsync(false)
						})
						if a.availableUpdate != nil {
							updBtn := ui.Row(c.Key("cfg-apply-upd")).Padding(7, 14).Radius(8).Gap(6).
								AlignItems(ui.Center).Background(pal.coral)
							if updBtn.Hovered() && !a.updating {
								updBtn.Opacity(0.9)
							}
							if updBtn.Clicked() && !a.updating {
								a.applyUpdateAsync()
							}
							updBtn.Children(func() {
								ui.Icon(c, iconDownload).Width(14).Height(14).TextColor(ui.Hex("#ffffff"))
								lbl := "立即升级到 " + a.availableUpdate.TagName
								if a.updating {
									lbl = fmt.Sprintf("升级中 %.0f%%", a.updateProgress*100)
								}
								ui.Text(c, lbl).FontSize(12).Bold().TextColor(ui.Hex("#ffffff"))
							})
						}
					})
				})

				// Card 3: GitHub & Links
				ui.Column(c).FillWidth().Padding(16, 18).Radius(14).Border(1, pal.border).Background(pal.cardBg).Gap(10).Children(func() {
					ui.Text(c, "开源与链接").FontSize(14).Bold().TextColor(pal.text)
					a.renderLinkRow(c, "link-repo", "GitHub 仓库主页", githubRepoURL, pal)
					ui.Divider(c)
					a.renderLinkRow(c, "link-releases", "版本发布记录 (Releases)", githubReleasesURL, pal)
					ui.Divider(c)
					a.renderLinkRow(c, "link-issues", "问题反馈与建议 (Issues)", githubIssuesURL, pal)
				})
			})
		})

		// Footer status bar
		ui.Row(c).FillWidth().MinWidth(0).Padding(5, 18, 8, 18).Gap(12).AlignItems(ui.Center).Background(pal.sidebarBg).Children(func() {
			ui.Text(c, singleLineSummary(a.statusText, 80)).FontSize(11).TextColor(pal.muted).Grow(1).MinWidth(0).SingleLine().MaxLines(1)
			ui.Text(c, "MIT License").FontSize(11).TextColor(pal.muted).Shrink(0)
		})
	})
}

func (a *desktopApp) renderIconButton(c *ui.Context, key string, ic *ui.SVG, tip string, active, disabled, badge bool, pal brandPalette, onClick func()) {
	btn := ui.Box(c.Key(key)).Width(30).Height(30).Radius(8).Center().Tooltip(tip)
	icCol := pal.muted
	if active {
		btn.Background(pal.soft).Border(1, pal.primary.Alpha(0.5))
		icCol = pal.primary
	} else if !disabled && btn.Hovered() {
		btn.Background(pal.soft).Border(1, pal.border)
		icCol = pal.primary
	} else {
		btn.Background(pal.cardBg).Border(1, pal.border)
	}
	if disabled {
		btn.Opacity(0.45)
	} else if btn.Clicked() {
		onClick()
	}
	btn.Children(func() {
		ui.Icon(c, ic).Width(15).Height(15).TextColor(icCol)
		if badge {
			ui.Box(c).Absolute().Top(4).Right(4).Width(6).Height(6).Radius(3).Background(pal.coral)
		}
	})
}

func (a *desktopApp) renderPillButton(c *ui.Context, key string, ic *ui.SVG, label string, primary, disabled bool, pal brandPalette, onClick func()) {
	btn := ui.Row(c.Key(key)).Padding(7, 13).Radius(8).Gap(6).AlignItems(ui.Center)
	fg := pal.text
	icCol := pal.primary
	if primary {
		bg := pal.primary
		if btn.Hovered() && !disabled {
			bg = pal.primaryDark
		}
		btn.Background(bg)
		fg = pal.primaryText
		icCol = pal.primaryText
	} else {
		bg := pal.mainBg
		if btn.Hovered() && !disabled {
			bg = pal.soft
		}
		btn.Background(bg).Border(1, pal.border)
	}
	if disabled {
		btn.Opacity(0.5)
	} else if btn.Clicked() {
		onClick()
	}
	btn.Children(func() {
		ui.Icon(c, ic).Width(14).Height(14).TextColor(icCol)
		ui.Text(c, label).FontSize(12).Bold().TextColor(fg)
	})
}

func (a *desktopApp) renderLinkRow(c *ui.Context, key, title, targetURL string, pal brandPalette) {
	row := ui.Row(c.Key(key)).FillWidth().Padding(6, 8).Radius(8).AlignItems(ui.Center).Gap(8)
	if row.Hovered() {
		row.Background(pal.soft)
	}
	if row.Clicked() {
		_ = mygo.Shell.OpenExternal(targetURL)
	}
	row.Children(func() {
		ui.Column(c).Grow(1).Gap(2).Children(func() {
			ui.Text(c, title).FontSize(13).Bold().TextColor(pal.text)
			ui.Text(c, targetURL).FontSize(11).TextColor(pal.primary)
		})
		ui.Icon(c, iconExternalLink).Width(14).Height(14).TextColor(pal.muted)
	})
}
