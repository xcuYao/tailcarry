package main

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"tailcarry/internal/geo"
	"tailcarry/internal/tsclient"
)

type globeNode struct {
	Code      string
	Name      string
	Latency   time.Duration
	Coord     geo.Coord
	IsNearest bool
	IsCustom  bool
	Estimated bool
}

type globeState struct {
	origin       geo.Coord
	hasOrigin    bool
	originCity   string
	nodes        []globeNode
	resolving    bool
	yaw          float64 // degrees, longitude facing viewer
	pitch        float64 // degrees, latitude facing viewer
	targetYaw    float64
	targetPitch  float64
	zoom         float64 // 0.72 .. 2.8, default 1.0
	targetZoom   float64
	focusing     bool
	autoSpin     bool
	lastFrame    time.Time
	selectedCode string
	hoveredCode  string
}

func newGlobeState() globeState {
	return globeState{
		yaw:        112, // East Asia / Pacific default until origin resolves
		pitch:      24,
		zoom:       1.0,
		targetZoom: 1.0,
		autoSpin:   true,
	}
}

// resolveGlobeAsync resolves coordinates for the local public IP and all DERP
// regions in rep (using built-in official table + GeoIP for self and custom DERPs).
func (a *desktopApp) resolveGlobeAsync(rep tsclient.NetcheckReport) {
	a.globe.resolving = true
	a.invalidate()

	go func() {
		ctx := a.ctx

		// 1. Resolve user's public IP -> origin coordinate.
		var origin geo.Coord
		var hasOrigin bool
		if ip := geo.ExtractIPv4(rep.IPv4); ip != "" {
			if c, err := geo.LookupIP(ctx, ip); err == nil {
				origin = c
				hasOrigin = true
			}
		}

		// 2. Fetch custom DERP IPs via `tailscale debug derp-map` if available.
		var derpIPs map[string]string
		if a.ts != nil {
			derpIPs, _ = a.ts.DERPNodeIPs(ctx)
		}

		// 3. Resolve each reachable DERP region concurrently (official table is instant;
		//    unknown/custom regions fall back to GeoIP on their derp-map IP).
		nodes := make([]globeNode, 0, len(rep.Regions))
		var customIdx []int
		for _, r := range rep.Regions {
			if r.Latency <= 0 {
				continue
			}
			isNearest := strings.EqualFold(r.Name, rep.NearestDERP) || strings.EqualFold(r.Code, rep.NearestDERP)
			if c, ok := geo.LookupDERP(r.Code, r.Name); ok {
				nodes = append(nodes, globeNode{
					Code:      r.Code,
					Name:      r.Name,
					Latency:   r.Latency,
					Coord:     c,
					IsNearest: isNearest,
				})
				continue
			}
			idx := len(nodes)
			nodes = append(nodes, globeNode{
				Code:      r.Code,
				Name:      r.Name,
				Latency:   r.Latency,
				IsNearest: isNearest,
				IsCustom:  true,
				Estimated: true,
			})
			customIdx = append(customIdx, idx)
		}

		if len(customIdx) > 0 && len(derpIPs) > 0 {
			var wg sync.WaitGroup
			for _, idx := range customIdx {
				code := strings.ToLower(nodes[idx].Code)
				ip := derpIPs[code]
				if ip == "" {
					continue
				}
				wg.Add(1)
				go func(i int, targetIP string) {
					defer wg.Done()
					if c, err := geo.LookupIP(ctx, targetIP); err == nil {
						nodes[i].Coord = c
						nodes[i].Estimated = false
					}
				}(idx, ip)
			}
			wg.Wait()
		}

		// If origin GeoIP failed, fall back to the nearest resolved DERP or Beijing.
		if !hasOrigin {
			for _, n := range nodes {
				if n.IsNearest && !n.Estimated {
					origin = geo.Coord{Lat: n.Coord.Lat, Lon: n.Coord.Lon, City: "本机（估算）"}
					hasOrigin = true
					break
				}
			}
			if !hasOrigin {
				origin = geo.Coord{Lat: 35.0, Lon: 112.0, City: "本机"}
				hasOrigin = true
			}
		}

		// Place any still-unresolved custom DERP near origin with a slight deterministic offset
		// so its arc is still clearly visible on the globe.
		estCount := 0
		for i := range nodes {
			if nodes[i].Estimated {
				estCount++
				// Spread slightly east/south around origin based on latency.
				deg := math.Min(18.0, math.Max(3.5, float64(nodes[i].Latency.Milliseconds())/12.0))
				angle := float64(estCount) * 1.15
				nodes[i].Coord = geo.Coord{
					Lat:  clampF(origin.Lat+deg*0.55*math.Sin(angle), -75, 75),
					Lon:  wrapLon(origin.Lon + deg*math.Cos(angle)),
					City: nodes[i].Name,
				}
			}
		}

		mygo.RunOnMain(func() {
			a.globe.resolving = false
			a.globe.origin = origin
			a.globe.hasOrigin = hasOrigin
			a.globe.originCity = origin.City
			a.globe.nodes = nodes
			a.globe.targetYaw = origin.Lon
			a.globe.targetPitch = clampF(origin.Lat*0.75, -45, 45)
			a.globe.focusing = true
			a.invalidate()
		})
	}()
}

func (a *desktopApp) focusGlobeOn(lat, lon float64, code string) {
	a.globe.targetYaw = lon
	a.globe.targetPitch = clampF(lat*0.75, -55, 55)
	a.globe.focusing = true
	a.globe.autoSpin = false
	a.globe.selectedCode = code
	a.invalidate()
}

type vec3 struct{ x, y, z float64 }

func latLonToVec3(latDeg, lonDeg float64) vec3 {
	lat := latDeg * math.Pi / 180.0
	lon := lonDeg * math.Pi / 180.0
	cl := math.Cos(lat)
	return vec3{
		x: cl * math.Sin(lon),
		y: math.Sin(lat),
		z: cl * math.Cos(lon),
	}
}

func rotateVec3(v vec3, yawDeg, pitchDeg float64) vec3 {
	yaw := yawDeg * math.Pi / 180.0
	pitch := pitchDeg * math.Pi / 180.0
	cy, sy := math.Cos(yaw), math.Sin(yaw)
	cp, sp := math.Cos(pitch), math.Sin(pitch)

	// Rotate around Y by -yaw so longitude = yawDeg faces +Z.
	x1 := v.x*cy - v.z*sy
	z1 := v.x*sy + v.z*cy
	y1 := v.y

	// Rotate around X by pitch so latitude = pitchDeg faces +Z.
	y2 := y1*cp - z1*sp
	z2 := y1*sp + z1*cp
	return vec3{x: x1, y: y2, z: z2}
}

func slerpVec3(u, v vec3, t float64) vec3 {
	dot := clampF(u.x*v.x+u.y*v.y+u.z*v.z, -1, 1)
	omega := math.Acos(dot)
	if omega < 0.005 {
		x := u.x + (v.x-u.x)*t
		y := u.y + (v.y-u.y)*t
		z := u.z + (v.z-u.z)*t
		l := math.Sqrt(x*x + y*y + z*z)
		if l == 0 {
			return u
		}
		return vec3{x / l, y / l, z / l}
	}
	so := math.Sin(omega)
	s0 := math.Sin((1-t)*omega) / so
	s1 := math.Sin(t*omega) / so
	return vec3{
		x: s0*u.x + s1*v.x,
		y: s0*u.y + s1*v.y,
		z: s0*u.z + s1*v.z,
	}
}

func clampF(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func wrapLon(lon float64) float64 {
	for lon > 180 {
		lon -= 360
	}
	for lon < -180 {
		lon += 360
	}
	return lon
}

func shortestAngleDelta(from, to float64) float64 {
	d := wrapLon(to - from)
	return d
}

func latencyColor(d time.Duration) ui.Color {
	ms := float64(d.Microseconds()) / 1000.0
	if ms <= 80 {
		return ui.Hex("#16A34A")
	}
	if ms <= 180 {
		return ui.Hex("#D97706")
	}
	return ui.Hex("#E85D4A")
}

func (a *desktopApp) renderGlobeCard(c *ui.Context, pal brandPalette) {
	g := &a.globe
	cardBg := pal.cardBg
	cardBorder := pal.border

	ui.Column(c.Key("globe-card")).FillWidth().MinWidth(0).Radius(16).
		Border(1, cardBorder).Background(cardBg).Clip().Children(func() {
		// Top HUD bar inside the bright light-theme card
		ui.Row(c).FillWidth().MinWidth(0).Padding(12, 16, 4, 16).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, "全球 DERP 拓扑视图").FontSize(14).Bold().TextColor(pal.text)
					if g.hasOrigin && g.originCity != "" {
						ui.Box(c).Padding(2, 8).Radius(10).Background(pal.primary.Alpha(0.12)).Children(func() {
							ui.Text(c, "本机 · "+g.originCity).FontSize(10).Bold().TextColor(pal.primary)
						})
					} else if g.resolving {
						ui.Text(c, "正在解析节点坐标…").FontSize(11).TextColor(pal.muted)
					}
				})
				ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
					legendDot(c, ui.Hex("#16A34A"), "<80ms", pal.muted)
					legendDot(c, ui.Hex("#D97706"), "80-180ms", pal.muted)
					legendDot(c, ui.Hex("#E85D4A"), ">180ms", pal.muted)
				})
			})

			// Compact HUD controls: Auto-spin toggle, Reset to origin, Re-run netcheck
			spinBtn := ui.Box(c.Key("globe-spin")).Padding(5, 9).Radius(8).
				Background(pal.mainBg).Border(1, cardBorder).Tooltip("切换地球自动旋转")
			if g.autoSpin {
				spinBtn.Border(1, pal.primary.Alpha(0.55)).Background(pal.soft)
			}
			if spinBtn.Hovered() {
				spinBtn.Background(pal.soft)
			}
			if spinBtn.Clicked() {
				g.autoSpin = !g.autoSpin
				g.focusing = false
			}
			spinBtn.Children(func() {
				lbl := "自转: 关"
				col := pal.muted
				if g.autoSpin {
					lbl = "自转: 开"
					col = pal.primary
				}
				ui.Text(c, lbl).FontSize(11).Bold().TextColor(col)
			})

			resetBtn := ui.Box(c.Key("globe-reset")).Padding(5, 9).Radius(8).
				Background(pal.mainBg).Border(1, cardBorder).Tooltip("回到本机视角")
			if resetBtn.Hovered() {
				resetBtn.Background(pal.soft)
			}
			if resetBtn.Clicked() && g.hasOrigin {
				g.selectedCode = ""
				g.targetZoom = 1.0
				a.focusGlobeOn(g.origin.Lat, g.origin.Lon, "")
				g.autoSpin = true
			}
			resetBtn.Children(func() {
				ui.Text(c, "回到本机").FontSize(11).Bold().TextColor(pal.text)
			})

			recheckTip := "重新进行网络体检"
			if a.netcheckRunning {
				recheckTip = "正在检测…"
			}
			a.renderIconButton(c, "btn-netcheck", iconRefresh, recheckTip, false, a.netcheckRunning, false, pal, a.runNetcheckAsync)
		})

		// Interactive 3D GPU Canvas (bright studio daylight style)
		canvas := ui.Box(c.Key("globe-canvas")).FillWidth().Height(310).Clip().HandleInput(func(ev ui.InputEvent) bool {
			if g.targetZoom <= 0 {
				g.targetZoom = 1.0
			}
			switch ev.Kind {
			case ui.InputZoom:
				if ev.Scale > 0 {
					g.targetZoom = clampF(g.targetZoom*float64(ev.Scale), 0.72, 2.8)
					return true
				}
			case ui.InputScroll:
				// Mouse wheel (non-precise) or modifier+scroll zooms the globe,
				// while normal trackpad two-finger scroll still scrolls the page.
				if !ev.Precise || ev.Mods != 0 {
					if ev.DY != 0 {
						factor := math.Exp(-float64(ev.DY) * 0.0045)
						g.targetZoom = clampF(g.targetZoom*factor, 0.72, 2.8)
						return true
					}
				}
			}
			return false
		})
		if dx, dy, ok := canvas.Dragged(); ok {
			g.autoSpin = false
			g.focusing = false
			sens := 1.0 / math.Max(0.7, g.zoom)
			g.yaw = wrapLon(g.yaw - float64(dx)*0.42*sens)
			g.pitch = clampF(g.pitch+float64(dy)*0.35*sens, -75, 75)
		}
		mx, my, pointerInside := canvas.PointerPosition()

		canvas.Draw(func(p *ui.Painter, r ui.Rect) {
			now := p.Now()
			if g.zoom <= 0 {
				g.zoom = 1.0
			}
			if g.targetZoom <= 0 {
				g.targetZoom = 1.0
			}
			if !g.lastFrame.IsZero() {
				dt := now.Sub(g.lastFrame).Seconds()
				if dt > 0 && dt < 0.2 {
					// Smoothly ease zoom toward targetZoom.
					if math.Abs(g.targetZoom-g.zoom) > 0.001 {
						g.zoom += (g.targetZoom - g.zoom) * math.Min(1.0, dt*14.0)
					} else {
						g.zoom = g.targetZoom
					}
					if g.focusing {
						dyaw := shortestAngleDelta(g.yaw, g.targetYaw)
						dpitch := g.targetPitch - g.pitch
						step := math.Min(1.0, dt*6.0)
						g.yaw = wrapLon(g.yaw + dyaw*step)
						g.pitch = clampF(g.pitch+dpitch*step, -75, 75)
						if math.Abs(dyaw) < 0.25 && math.Abs(dpitch) < 0.25 {
							g.yaw = g.targetYaw
							g.pitch = g.targetPitch
							g.focusing = false
						}
					} else if g.autoSpin && !canvas.Dragging() {
						g.yaw = wrapLon(g.yaw + dt*5.5)
					}
				}
			}
			g.lastFrame = now
			p.AnimationFrame()

			cx := r.X + r.W*0.5
			cy := r.Y + r.H*0.5
			rad := float32(math.Min(float64(r.W), float64(r.H))) * 0.44 * float32(g.zoom)
			if rad < 40 {
				return
			}

			// 1. Bright warm-ivory studio backdrop
			p.FillRadialGradient(r, ui.RadialGradient{
				Center: ui.Point{X: 0.5, Y: 0.5},
				Radius: rad * 2.0,
				Stops: []ui.GradientStop{
					{Color: ui.Hex("#FFFFFF"), At: 0},
					{Color: ui.Hex("#FAF7F2"), At: 0.65},
					{Color: ui.Hex("#F3ECE4"), At: 1},
				},
				Oklab: true,
			}, 0)

			// 2. Soft sky-blue outer ambient halo & ground shadow
			haloR := rad * 1.18
			p.FillRadialGradient(ui.Rect{X: cx - haloR, Y: cy - haloR, W: haloR * 2, H: haloR * 2}, ui.RadialGradient{
				Center: ui.Point{X: 0.5, Y: 0.5},
				Radius: haloR,
				Stops: []ui.GradientStop{
					{Color: ui.Hex("#93C5FD").Alpha(0.24), At: 0.72},
					{Color: ui.Hex("#BFDBFE").Alpha(0.08), At: 0.88},
					{Color: ui.Transparent, At: 1},
				},
			}, haloR)

			// 3. Bright porcelain / sky-tinted 3D Sphere body
			sphereRect := ui.Rect{X: cx - rad, Y: cy - rad, W: rad * 2, H: rad * 2}
			p.FillRadialGradient(sphereRect, ui.RadialGradient{
				Center: ui.Point{X: 0.35, Y: 0.28},
				Radius: rad * 1.25,
				Stops: []ui.GradientStop{
					{Color: ui.Hex("#FFFFFF"), At: 0},
					{Color: ui.Hex("#EFF6FF"), At: 0.45},
					{Color: ui.Hex("#DBEAFE"), At: 0.82},
					{Color: ui.Hex("#C3D9F5"), At: 1},
				},
				Oklab: true,
			}, rad)

			// 4. Delicate 3D Lat/Lon graticule
			gridCol := ui.Hex("#64748B").Alpha(0.13)
			for lat := -60.0; lat <= 60.0; lat += 30.0 {
				drawSpherePolyline(p, cx, cy, rad, g.yaw, g.pitch, func(i int) (float64, float64) {
					return lat, -180 + float64(i)*6.0
				}, 61, 0.75, gridCol)
			}
			for lon := -180.0; lon < 180.0; lon += 30.0 {
				drawSpherePolyline(p, cx, cy, rad, g.yaw, g.pitch, func(i int) (float64, float64) {
					return -84 + float64(i)*6.0, lon
				}, 29, 0.75, gridCol)
			}

			// 5. Crisp world continent outlines (warm slate-blue on bright globe)
			landHalo := ui.Hex("#93C5FD").Alpha(0.32)
			landStroke := ui.Hex("#4B6B8A").Alpha(0.75)
			for _, poly := range geo.WorldPolylines {
				drawLatLonPoly(p, cx, cy, rad, g.yaw, g.pitch, poly, 2.4, landHalo)
				drawLatLonPoly(p, cx, cy, rad, g.yaw, g.pitch, poly, 1.15, landStroke)
			}

			// Crisp sphere rim
			p.Stroke(sphereRect, ui.Hex("#93B4D8").Alpha(0.55), rad, 1.15)

			if !g.hasOrigin {
				return
			}

			tSec := float64(now.UnixMilli()) / 1000.0
			originV := latLonToVec3(g.origin.Lat, g.origin.Lon)

			// Detect hover among front-hemisphere nodes first.
			hoveredIdx := -1
			bestDist := float32(20.0)
			type projNode struct {
				sx, sy  float32
				visible bool
				v       vec3
			}
			projected := make([]projNode, len(g.nodes))
			for i, n := range g.nodes {
				v := latLonToVec3(n.Coord.Lat, n.Coord.Lon)
				rv := rotateVec3(v, g.yaw, g.pitch)
				sx := cx + float32(rv.x)*rad
				sy := cy - float32(rv.y)*rad
				vis := rv.z > -0.05
				projected[i] = projNode{sx: sx, sy: sy, visible: vis, v: v}
				if vis && pointerInside {
					d := float32(math.Hypot(float64(mx-sx), float64(my-sy)))
					if d < bestDist {
						bestDist = d
						hoveredIdx = i
					}
				}
			}
			if hoveredIdx >= 0 {
				g.hoveredCode = g.nodes[hoveredIdx].Code
			} else {
				g.hoveredCode = ""
			}

			// 6. 3D Elevated Great-Circle Arcs from origin to every DERP node
			for i, n := range g.nodes {
				pn := projected[i]
				col := latencyColor(n.Latency)
				isFocus := n.IsNearest || (g.selectedCode != "" && strings.EqualFold(n.Code, g.selectedCode)) || i == hoveredIdx
				dot := clampF(originV.x*pn.v.x+originV.y*pn.v.y+originV.z*pn.v.z, -1, 1)
				omega := math.Acos(dot)
				archH := clampF(0.08+0.25*(omega/math.Pi), 0.08, 0.33)

				const steps = 28
				var seg [][2]float32
				flush := func() {
					if len(seg) >= 2 {
						if isFocus {
							p.StrokePolyline(seg, 4.4, col.Alpha(0.22))
							p.StrokePolyline(seg, 2.0, col.Alpha(0.95))
						} else {
							p.StrokePolyline(seg, 1.15, col.Alpha(0.50))
						}
					}
					seg = seg[:0]
				}
				for s := 0; s <= steps; s++ {
					t := float64(s) / float64(steps)
					pt := slerpVec3(originV, pn.v, t)
					elev := 1.0 + archH*math.Sin(math.Pi*t)
					rv := rotateVec3(vec3{pt.x * elev, pt.y * elev, pt.z * elev}, g.yaw, g.pitch)
					if rv.z >= 0 || (rv.x*rv.x+rv.y*rv.y) >= 0.995 {
						seg = append(seg, [2]float32{cx + float32(rv.x)*rad, cy - float32(rv.y)*rad})
					} else {
						flush()
					}
				}
				flush()

				// Animated traveling light pulse along nearest, focused, or top-6 nodes.
				if isFocus || i < 6 {
					speed := 0.38
					if n.IsNearest {
						speed = 0.55
					}
					phase := math.Mod(tSec*speed+float64(i)*0.19, 1.0)
					pt := slerpVec3(originV, pn.v, phase)
					elev := 1.0 + archH*math.Sin(math.Pi*phase)
					rv := rotateVec3(vec3{pt.x * elev, pt.y * elev, pt.z * elev}, g.yaw, g.pitch)
					if rv.z >= 0 || (rv.x*rv.x+rv.y*rv.y) >= 0.995 {
						px := cx + float32(rv.x)*rad
						py := cy - float32(rv.y)*rad
						p.Fill(ui.Rect{X: px - 4.5, Y: py - 4.5, W: 9, H: 9}, col.Alpha(0.28), 4.5)
						p.Fill(ui.Rect{X: px - 2.3, Y: py - 2.3, W: 4.6, H: 4.6}, col, 2.3)
						p.Fill(ui.Rect{X: px - 1.0, Y: py - 1.0, W: 2.0, H: 2.0}, ui.Hex("#FFFFFF"), 1.0)
					}
				}
			}

			// 7. DERP node markers on front hemisphere
			for i, n := range g.nodes {
				pn := projected[i]
				if !pn.visible {
					continue
				}
				col := latencyColor(n.Latency)
				isFocus := n.IsNearest || (g.selectedCode != "" && strings.EqualFold(n.Code, g.selectedCode)) || i == hoveredIdx
				if isFocus {
					pulse := float32(6.5 + 3.5*math.Sin(tSec*3.8))
					p.Fill(ui.Rect{X: pn.sx - pulse, Y: pn.sy - pulse, W: pulse * 2, H: pulse * 2}, col.Alpha(0.24), pulse)
					p.Fill(ui.Rect{X: pn.sx - 4.2, Y: pn.sy - 4.2, W: 8.4, H: 8.4}, col, 4.2)
					p.Fill(ui.Rect{X: pn.sx - 1.8, Y: pn.sy - 1.8, W: 3.6, H: 3.6}, ui.Hex("#FFFFFF"), 1.8)
				} else {
					p.Fill(ui.Rect{X: pn.sx - 2.8, Y: pn.sy - 2.8, W: 5.6, H: 5.6}, col.Alpha(0.92), 2.8)
				}
			}

			// 8. Origin (self) pulsing beacon
			orv := rotateVec3(originV, g.yaw, g.pitch)
			if orv.z > -0.05 {
				ox := cx + float32(orv.x)*rad
				oy := cy - float32(orv.y)*rad
				pulse := float32(8.0 + 4.5*math.Sin(tSec*3.2))
				p.Stroke(ui.Rect{X: ox - pulse, Y: oy - pulse, W: pulse * 2, H: pulse * 2}, ui.Hex("#2563EB").Alpha(0.45), pulse, 1.3)
				p.Fill(ui.Rect{X: ox - 5.0, Y: oy - 5.0, W: 10, H: 10}, ui.Hex("#2563EB").Alpha(0.24), 5.0)
				p.Fill(ui.Rect{X: ox - 3.4, Y: oy - 3.4, W: 6.8, H: 6.8}, ui.Hex("#2563EB"), 3.4)
				p.Fill(ui.Rect{X: ox - 1.4, Y: oy - 1.4, W: 2.8, H: 2.8}, ui.Hex("#FFFFFF"), 1.4)
				p.Text(ox+8, oy-6, "本机", 11, ui.Hex("#1E3A5F"))
			}

			// 9. Frosted light tooltip badge for hovered or selected node
			tipIdx := hoveredIdx
			if tipIdx < 0 && g.selectedCode != "" {
				for i, n := range g.nodes {
					if strings.EqualFold(n.Code, g.selectedCode) && projected[i].visible {
						tipIdx = i
						break
					}
				}
			}
			if tipIdx >= 0 {
				n := g.nodes[tipIdx]
				pn := projected[tipIdx]
				ms := float64(n.Latency.Microseconds()) / 1000.0
				tag := ""
				if n.IsCustom {
					tag = " · 自建"
				}
				label := fmt.Sprintf("%s (%s) · %.1f ms%s", n.Name, n.Code, ms, tag)
				tw := float32(len([]rune(label)))*7.2 + 22
				th := float32(24)
				tx := pn.sx + 10
				ty := pn.sy - th - 6
				if tx+tw > r.X+r.W-8 {
					tx = pn.sx - tw - 10
				}
				if ty < r.Y+6 {
					ty = pn.sy + 10
				}
				box := ui.Rect{X: tx, Y: ty, W: tw, H: th}
				p.Fill(box, ui.Hex("#FFFFFF").Alpha(0.95), 7)
				p.Stroke(box, latencyColor(n.Latency).Alpha(0.75), 7, 1.1)
				p.Text(tx+9, ty+5, label, 11, ui.Hex("#2D241E"))
			}
		})

		// Subtle bottom hint bar
		ui.Row(c).FillWidth().Padding(2, 16, 10, 16).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "拖拽旋转 · 双指捏合 / 滚轮缩放 · 悬停查看延迟 · 点击下方排行聚焦机房").FontSize(10.5).TextColor(pal.muted)
		})
	})
}

func drawSpherePolyline(p *ui.Painter, cx, cy, rad float32, yaw, pitch float64, fn func(int) (float64, float64), count int, width float32, col ui.Color) {
	var seg [][2]float32
	for i := 0; i < count; i++ {
		lat, lon := fn(i)
		rv := rotateVec3(latLonToVec3(lat, lon), yaw, pitch)
		if rv.z >= 0 {
			seg = append(seg, [2]float32{cx + float32(rv.x)*rad, cy - float32(rv.y)*rad})
		} else {
			if len(seg) >= 2 {
				p.StrokePolyline(seg, width, col)
			}
			seg = seg[:0]
		}
	}
	if len(seg) >= 2 {
		p.StrokePolyline(seg, width, col)
	}
}

func drawLatLonPoly(p *ui.Painter, cx, cy, rad float32, yaw, pitch float64, pts [][2]float64, width float32, col ui.Color) {
	var seg [][2]float32
	for _, pt := range pts {
		rv := rotateVec3(latLonToVec3(pt[0], pt[1]), yaw, pitch)
		if rv.z >= 0 {
			seg = append(seg, [2]float32{cx + float32(rv.x)*rad, cy - float32(rv.y)*rad})
		} else {
			if len(seg) >= 2 {
				p.StrokePolyline(seg, width, col)
			}
			seg = seg[:0]
		}
	}
	if len(seg) >= 2 {
		p.StrokePolyline(seg, width, col)
	}
}
