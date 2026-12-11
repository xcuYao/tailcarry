package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"tailcarry/internal/events"
	"tailcarry/internal/peerapi"
	"tailcarry/internal/sender"
	"tailcarry/internal/service"
	"tailcarry/internal/tsclient"
	"tailcarry/internal/ui"
)

var version = "0.1.0"

func main() {
	log.SetFlags(log.Ltime)
	doubleClicked := len(os.Args) < 2
	sub := "serve"
	var args []string
	if doubleClicked {
		args = []string{"--open"}
	} else {
		sub = os.Args[1]
		args = os.Args[2:]
	}
	var err error
	switch sub {
	case "serve":
		err = cmdServe(args)
	case "send":
		err = cmdSend(args)
	case "msg":
		err = cmdMsg(args)
	case "peers":
		err = cmdPeers(args)
	case "inbox":
		err = cmdInbox(args)
	case "service":
		err = cmdService(args)
	case "version", "-v", "--version":
		fmt.Printf("tailcarry %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", sub)
		usage()
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "tailcarry %s: %v\n", sub, err)
		if doubleClicked && runtime.GOOS == "windows" {
			fmt.Fprint(os.Stderr, "\n按回车键退出...")
			var line string
			_, _ = fmt.Scanln(&line)
		}
		os.Exit(1)
	}
}

func usage() {
	fmt.Print(`TailCarry (tailcarry) — send files and messages between devices in your Tailscale network

Usage:
  tailcarry serve   [flags]              Start receiving files/messages (and optional local web UI)
  tailcarry send    <peer> <file>...     Send file(s) to a tailnet device
  tailcarry msg     <peer> <text...>     Send a text message (use "-" to read from stdin)
  tailcarry peers                        List tailnet devices and show which run TailCarry
  tailcarry inbox   [-n 20] [-f]         Show or follow received files and messages
  tailcarry service install|uninstall    Register/remove autostart background service
  tailcarry version                      Print version
`)
}

func defaultInbox() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "tailcarry-inbox"
	}
	var newDir, oldDir string
	if runtime.GOOS == "linux" {
		newDir = filepath.Join(home, "tailcarry-inbox")
		oldDir = filepath.Join(home, "tsdrop-inbox")
	} else {
		newDir = filepath.Join(home, "Downloads", "TailCarry")
		oldDir = filepath.Join(home, "Downloads", "tsdrop")
	}
	if _, err := os.Stat(newDir); err == nil {
		return newDir
	}
	if st, err := os.Stat(oldDir); err == nil && st.IsDir() {
		return oldDir
	}
	return newDir
}

func defaultUIAddr() string {
	if runtime.GOOS == "linux" {
		return "false"
	}
	return ui.DefaultAddr
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	inbox := fs.String("inbox", defaultInbox(), "directory to save received files and messages.log")
	port := fs.Int("port", peerapi.DefaultPort, "TCP port to listen on Tailscale IPs")
	uiAddr := fs.String("ui", defaultUIAddr(), "local web UI address (e.g. 127.0.0.1:7798), or 'false' to disable")
	allow := fs.String("allow", "", "comma-separated allowlist of peer names, tags (tag:server), logins, or IPs")
	maxSizeStr := fs.String("max-size", "20GB", "maximum single file size (e.g. 20GB, 500MB, 0 for unlimited)")
	openBrowser := fs.Bool("open", false, "open the web UI in the default browser on start")
	notify := fs.Bool("notify", runtime.GOOS == "darwin", "show desktop notifications on macOS when receiving items")
	_ = fs.Parse(args)

	maxSize, err := parseSize(*maxSizeStr)
	if err != nil {
		return fmt.Errorf("invalid --max-size: %w", err)
	}
	absInbox, err := filepath.Abs(expandHome(*inbox))
	if err != nil {
		return err
	}

	ts, err := tsclient.NewCLI()
	if err != nil {
		return err
	}
	st, err := peerapi.NewStore(absInbox, maxSize)
	if err != nil {
		return fmt.Errorf("init inbox %s: %w", absInbox, err)
	}
	ev, err := events.Open(absInbox)
	if err != nil {
		return fmt.Errorf("init event log: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *notify && runtime.GOOS == "darwin" {
		go macNotifyLoop(ctx, ev)
	}

	log.Printf("tailcarry %s starting (inbox=%s, max-size=%s)", version, absInbox, *maxSizeStr)

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	peerSrv := &peerapi.Server{
		TS:      ts,
		Store:   st,
		Events:  ev,
		Allow:   peerapi.ParseAllowList(*allow),
		Version: version,
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := peerSrv.ListenAndServe(ctx, *port); err != nil {
			errCh <- err
		}
	}()

	if *uiAddr != "" && strings.ToLower(*uiAddr) != "false" && strings.ToLower(*uiAddr) != "off" {
		uiSrv := ui.NewServer(ts, sender.New(*port), ev, absInbox, version)
		httpSrv := &http.Server{
			Addr:              *uiAddr,
			Handler:           uiSrv.Handler(),
			ReadHeaderTimeout: 15 * time.Second,
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-ctx.Done()
			_ = httpSrv.Close()
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			url := "http://" + *uiAddr
			log.Printf("web UI available at %s", url)
			if *openBrowser {
				_ = ui.OpenPath(url)
			}
			if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("ui listen %s: %w", *uiAddr, err)
			}
		}()
	}

	select {
	case <-ctx.Done():
		log.Println("shutting down…")
	case err := <-errCh:
		stop()
		wg.Wait()
		return err
	}
	wg.Wait()
	return nil
}

func cmdSend(args []string) error {
	fs := flag.NewFlagSet("send", flag.ExitOnError)
	port := fs.Int("port", peerapi.DefaultPort, "peer tailcarry port")
	_ = fs.Parse(args)
	if fs.NArg() < 2 {
		return errors.New("usage: tailcarry send [--port 7799] <peer> <file>...")
	}
	peerQuery := fs.Arg(0)
	files := fs.Args()[1:]

	ctx := context.Background()
	target, err := resolvePeer(ctx, peerQuery)
	if err != nil {
		return err
	}
	cli := sender.New(*port)

	var failed int
	for _, f := range files {
		start := time.Now()
		saved, err := cli.SendFile(ctx, target, f, func(sent, total int64) {
			if total > 0 {
				pct := float64(sent) * 100 / float64(total)
				fmt.Fprintf(os.Stderr, "\r%s -> %s: %s / %s (%.1f%%)",
					filepath.Base(f), target.Name, fmtBytes(sent), fmtBytes(total), pct)
			}
		})
		fmt.Fprintln(os.Stderr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "FAILED %s: %v\n", f, err)
			failed++
			continue
		}
		fmt.Printf("sent %s -> %s as %q (%s, sha256:%s, %s)\n",
			f, target.Name, saved.Name, fmtBytes(saved.Size), saved.SHA256[:12], time.Since(start).Round(time.Millisecond))
	}
	if failed > 0 {
		return fmt.Errorf("%d file(s) failed", failed)
	}
	return nil
}

func cmdMsg(args []string) error {
	fs := flag.NewFlagSet("msg", flag.ExitOnError)
	port := fs.Int("port", peerapi.DefaultPort, "peer tailcarry port")
	_ = fs.Parse(args)
	if fs.NArg() < 2 {
		return errors.New("usage: tailcarry msg [--port 7799] <peer> <text...>  (or '-' for stdin)")
	}
	peerQuery := fs.Arg(0)
	var text string
	if fs.NArg() == 2 && fs.Arg(1) == "-" {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, peerapi.MaxMessageSize+1))
		if err != nil {
			return err
		}
		text = strings.TrimRight(string(b), "\r\n")
	} else {
		text = strings.Join(fs.Args()[1:], " ")
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("message is empty")
	}

	ctx := context.Background()
	target, err := resolvePeer(ctx, peerQuery)
	if err != nil {
		return err
	}
	cli := sender.New(*port)
	if _, err := cli.SendMessage(ctx, target, text); err != nil {
		return err
	}
	fmt.Printf("message sent to %s\n", target.Name)
	return nil
}

func cmdPeers(args []string) error {
	fs := flag.NewFlagSet("peers", flag.ExitOnError)
	port := fs.Int("port", peerapi.DefaultPort, "peer tailcarry port")
	_ = fs.Parse(args)

	ts, err := tsclient.NewCLI()
	if err != nil {
		return err
	}
	ctx := context.Background()
	self, err := ts.Self(ctx)
	if err != nil {
		return err
	}
	peers, err := ts.Peers(ctx)
	if err != nil {
		return err
	}
	cli := sender.New(*port)

	type row struct {
		p     tsclient.Peer
		ready bool
	}
	rows := make([]row, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		rows[i] = row{p: p}
		if !p.Online {
			continue
		}
		wg.Add(1)
		go func(idx int, peer tsclient.Peer) {
			defer wg.Done()
			if _, err := cli.Probe(ctx, peer); err == nil {
				rows[idx].ready = true
			}
		}(i, p)
	}
	wg.Wait()

	sort.Slice(rows, func(i, j int) bool {
		if rows[i].ready != rows[j].ready {
			return rows[i].ready
		}
		if rows[i].p.Online != rows[j].p.Online {
			return rows[i].p.Online
		}
		return rows[i].p.Name < rows[j].p.Name
	})

	selfIP, _ := self.PrimaryIP()
	fmt.Printf("Self: %s (%s, %s)\n\n", self.Name, selfIP, self.OS)
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tIP\tOS\tSTATUS\tTAILCARRY")
	for _, r := range rows {
		ip, _ := r.p.PrimaryIP()
		st := "offline"
		if r.p.Online {
			st = "online"
		}
		td := "-"
		if r.ready {
			td = "ready"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.p.Name, ip, r.p.OS, st, td)
	}
	return tw.Flush()
}

func cmdInbox(args []string) error {
	fs := flag.NewFlagSet("inbox", flag.ExitOnError)
	inbox := fs.String("inbox", defaultInbox(), "inbox directory")
	limit := fs.Int("n", 20, "number of recent events to display")
	follow := fs.Bool("f", false, "follow new events continuously")
	_ = fs.Parse(args)

	path := events.EventsPath(expandHome(*inbox))
	items, err := events.ReadRecent(path, "", *limit)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, e := range items {
		seen[e.ID] = true
		printEvent(e)
	}
	if !*follow {
		if len(items) == 0 {
			fmt.Printf("(inbox %s is empty)\n", expandHome(*inbox))
		}
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			latest, err := events.ReadRecent(path, "", 100)
			if err != nil {
				continue
			}
			for _, e := range latest {
				if !seen[e.ID] {
					seen[e.ID] = true
					printEvent(e)
				}
			}
		}
	}
}

func printEvent(e events.Event) {
	arrow := "←"
	if e.Dir == events.Out {
		arrow = "→"
	}
	ts := e.Time.Local().Format("2006-01-02 15:04:05")
	if e.Kind == events.KindFile {
		name := e.SavedAs
		if name == "" {
			name = e.FileName
		}
		fmt.Printf("%s  %s %s  [file] %s (%s)\n", ts, arrow, e.Peer, name, fmtBytes(e.Size))
		return
	}
	fmt.Printf("%s  %s %s  %s\n", ts, arrow, e.Peer, e.Text)
}

func cmdService(args []string) error {
	if len(args) < 1 {
		return errors.New("usage: tailcarry service install|uninstall [flags]")
	}
	action := args[0]
	fs := flag.NewFlagSet("service", flag.ExitOnError)
	system := fs.Bool("system", false, "Linux: install/uninstall system-wide systemd service")
	inbox := fs.String("inbox", "", "override inbox directory for the service")
	port := fs.Int("port", peerapi.DefaultPort, "peer port")
	uiAddr := fs.String("ui", defaultUIAddr(), "web UI address or 'false'")
	allow := fs.String("allow", "", "allowlist")
	_ = fs.Parse(args[1:])

	switch action {
	case "install":
		bin, err := os.Executable()
		if err != nil {
			return err
		}
		bin, _ = filepath.EvalSymlinks(bin)
		sargs := []string{"serve", "--port", strconv.Itoa(*port), "--ui", *uiAddr}
		if *inbox != "" {
			abs, err := filepath.Abs(expandHome(*inbox))
			if err != nil {
				return err
			}
			sargs = append(sargs, "--inbox", abs)
		}
		if *allow != "" {
			sargs = append(sargs, "--allow", *allow)
		}
		return service.Install(service.Options{Binary: bin, Args: sargs, System: *system})
	case "uninstall":
		return service.Uninstall(*system)
	default:
		return fmt.Errorf("unknown service action %q (use install or uninstall)", action)
	}
}

func resolvePeer(ctx context.Context, query string) (tsclient.Peer, error) {
	ts, err := tsclient.NewCLI()
	if err != nil {
		return tsclient.Peer{}, err
	}
	peers, err := ts.Peers(ctx)
	if err != nil {
		return tsclient.Peer{}, err
	}
	if self, err := ts.Self(ctx); err == nil {
		peers = append(peers, self)
	}
	return tsclient.Find(peers, query)
}

func macNotifyLoop(ctx context.Context, ev *events.Log) {
	ch, unsub := ev.Subscribe()
	defer unsub()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-ch:
			if !ok {
				return
			}
			if e.Dir != events.In || e.Error != "" {
				continue
			}
			body := e.Text
			if e.Kind == events.KindFile {
				body = fmt.Sprintf("收到文件：%s (%s)", e.SavedAs, fmtBytes(e.Size))
			}
			script := fmt.Sprintf("display notification %q with title %q", body, "TailCarry · "+e.Peer)
			_ = exec.Command("osascript", "-e", script).Run()
		}
	}
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

func parseSize(s string) (int64, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if s == "" || s == "0" {
		return 0, nil
	}
	mult := int64(1)
	suffixes := []struct {
		sfx string
		m   int64
	}{
		{"TB", 1 << 40}, {"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10},
		{"T", 1 << 40}, {"G", 1 << 30}, {"M", 1 << 20}, {"K", 1 << 10},
		{"B", 1},
	}
	for _, x := range suffixes {
		if strings.HasSuffix(s, x.sfx) {
			s = strings.TrimSpace(strings.TrimSuffix(s, x.sfx))
			mult = x.m
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return n * mult, nil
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
