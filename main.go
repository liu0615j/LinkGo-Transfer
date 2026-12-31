package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	AppName    = "链行互传"
	AppVersion = "0.1.23"
	basePort   = 18769
)

//go:embed panel.html
var panelHTML []byte

//go:embed phone.html
var phoneHTML []byte

//go:embed qrcode.js
var qrJS []byte

//go:embed icon.png
var iconPNG []byte

type fileItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Time string `json:"time"`
	path string
}

type textItem struct {
	ID   string `json:"id"`
	From string `json:"from"` // pc / phone
	Text string `json:"text"`
	Time string `json:"time"`
}

type address struct {
	IP   string `json:"ip"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

type app struct {
	token     string
	port      int
	recvDir   string
	sharedDir string

	showMu     sync.Mutex
	showWindow func()

	mu        sync.Mutex
	received  []fileItem
	shared    []fileItem
	texts     []textItem
	seq       int
	lastPhone time.Time

	srv *http.Server
}

func main() {
	noOpen := flag.Bool("no-open", false, "不自动打开面板（测试用）")
	browserFlag := flag.Bool("browser", false, "改用系统浏览器打开面板（排查用）")
	portFlag := flag.Int("port", basePort, "端口")
	recvFlag := flag.String("recv-dir", "", "接收目录（测试用）")
	flag.Parse()

	// 已有新版独立窗口在运行就把它唤到前面，不再开第二个；
	// 只有旧版在后台时不退回浏览器，直接开新版独立窗口（换个空端口）。
	if !*noOpen && !*browserFlag {
		for p := *portFlag; p < *portFlag+10; p++ {
			if pingInstance(p) && showInstance(p) {
				return
			}
		}
	} else {
		for p := *portFlag; p < *portFlag+10; p++ {
			if pingInstance(p) {
				if *browserFlag {
					openURL(fmt.Sprintf("http://127.0.0.1:%d/", p))
				}
				return
			}
		}
	}

	recvDir := *recvFlag
	if recvDir == "" {
		recvDir = loadRecvDir()
	}
	if recvDir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			home = "."
		}
		recvDir = filepath.Join(home, "Downloads", "链行互传")
	}
	if err := os.MkdirAll(recvDir, 0o755); err != nil {
		fatalBox("接收文件夹建不出来，请检查磁盘空间后重试。")
		return
	}
	cache, err := os.UserCacheDir()
	if err != nil || cache == "" {
		cache = os.TempDir()
	}
	sharedDir := filepath.Join(cache, "LinkGoTransfer", "shared")
	// 发给手机的是临时副本，每次启动清掉旧的，免得越积越多。
	_ = os.RemoveAll(sharedDir)
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		fatalBox("临时文件夹建不出来，请检查磁盘空间后重试。")
		return
	}

	a := &app{token: newToken(), recvDir: recvDir, sharedDir: sharedDir}

	var ln net.Listener
	for p := *portFlag; p < *portFlag+10; p++ {
		l, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", p))
		if err == nil {
			ln, a.port = l, p
			break
		}
	}
	if ln == nil {
		fatalBox("端口都被占了，关掉占用端口的软件或重启电脑再试。")
		return
	}

	a.srv = &http.Server{Handler: a.routes()}
	go func() { _ = a.srv.Serve(ln) }()
	url := fmt.Sprintf("http://127.0.0.1:%d/", a.port)
	if *noOpen {
		select {}
	}
	if *browserFlag {
		openURL(url)
		select {}
	}
	configDir, err := os.UserConfigDir()
	if err != nil || configDir == "" {
		configDir = os.TempDir()
	}
	// 独立窗口打开面板，不进浏览器；关掉窗口就是退出软件。
	// 手机扫码页不受影响，照常走局域网。
	if err := runPanelWindow(url, filepath.Join(configDir, "LinkGoTransfer"), a.registerShow); err != nil {
		openURL(url)
		select {}
	}
	_ = a.srv.Close()
}

func newToken() string {
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func pingInstance(port int) bool {
	client := &http.Client{Timeout: 600 * time.Millisecond}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/ping", port))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var v struct {
		App string `json:"app"`
	}
	return json.NewDecoder(resp.Body).Decode(&v) == nil && v.App == "linkgo-transfer"
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", a.handleRoot)
	mux.HandleFunc("/qrcode.js", a.localOnly(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write(qrJS)
	}))
	mux.HandleFunc("/icon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(iconPNG)
	})
	mux.HandleFunc("/api/ping", a.localOnly(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"app": "linkgo-transfer", "version": AppVersion})
	}))
	mux.HandleFunc("/api/state", a.localOnly(a.handleState))
	mux.HandleFunc("/api/share", a.localOnly(a.handleShare))
	mux.HandleFunc("/api/text", a.localOnly(func(w http.ResponseWriter, r *http.Request) {
		a.handleText(w, r, "pc")
	}))
	mux.HandleFunc("/api/open-folder", a.localOnly(a.handleOpenFolder))
	mux.HandleFunc("/api/open-received", a.localOnly(a.handleOpenReceived))
	mux.HandleFunc("/api/choose-folder", a.localOnly(a.handleChooseFolder))
	mux.HandleFunc("/api/received-file", a.localOnly(a.handleReceivedFile))
	mux.HandleFunc("/api/delete-received", a.localOnly(a.handleDeleteReceived))
	mux.HandleFunc("/api/delete-received-batch", a.localOnly(a.handleDeleteReceivedBatch))
	mux.HandleFunc("/api/delete-shared", a.localOnly(a.handleDeleteShared))
	mux.HandleFunc("/api/delete-shared-batch", a.localOnly(a.handleDeleteSharedBatch))
	mux.HandleFunc("/api/delete-text", a.localOnly(a.handleDeleteText))
	mux.HandleFunc("/api/window/show", a.localOnly(a.handleWindowShow))
	mux.HandleFunc("/api/quit", a.localOnly(a.handleQuit))

	mux.HandleFunc("/api/phone/state", a.phoneOnly(a.handlePhoneState))
	mux.HandleFunc("/api/phone/upload", a.phoneOnly(a.handlePhoneUpload))
	mux.HandleFunc("/api/phone/text", a.phoneOnly(func(w http.ResponseWriter, r *http.Request) {
		a.handleText(w, r, "phone")
	}))
	mux.HandleFunc("/api/phone/download/", a.phoneOnly(a.handleDownload))
	return mux
}

func isLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (a *app) localOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isLoopback(r) {
			http.Error(w, "这个页面只能在电脑上打开", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

func (a *app) phoneOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t := r.URL.Query().Get("t")
		if subtle.ConstantTimeCompare([]byte(t), []byte(a.token)) != 1 {
			http.Error(w, "链接不对，请重新扫电脑上的二维码", http.StatusForbidden)
			return
		}
		a.mu.Lock()
		a.lastPhone = time.Now()
		a.mu.Unlock()
		h(w, r)
	}
}

func (a *app) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if isLoopback(r) {
		_, _ = w.Write(panelHTML)
		return
	}
	t := r.URL.Query().Get("t")
	if subtle.ConstantTimeCompare([]byte(t), []byte(a.token)) != 1 {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><body style="font-family:sans-serif;padding:40px 20px;text-align:center"><h2>链接不对</h2><p>请重新扫电脑上「链行互传」的二维码。</p></body>`))
		return
	}
	a.mu.Lock()
	a.lastPhone = time.Now()
	a.mu.Unlock()
	_, _ = w.Write(phoneHTML)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// lanAddresses 找出电脑在局域网里的地址，排好序：最像家里 Wi-Fi 的排前面，
// 虚拟网卡（VMware、WSL、隧道之类）排后面，面板里可以切换。
func (a *app) lanAddresses() []address {
	type cand struct {
		addr  address
		score int
	}
	var cands []cand
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, ad := range addrs {
			var ip net.IP
			switch v := ad.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			ip4 := ip.To4()
			if ip4 == nil || !ip4.IsPrivate() {
				continue
			}
			score := 0
			s := ip4.String()
			switch {
			case strings.HasPrefix(s, "192.168."):
				score += 100
			case strings.HasPrefix(s, "10."):
				score += 60
			default: // 172.16–31
				score += 40
			}
			name := strings.ToLower(ifc.Name)
			for _, bad := range []string{"vmware", "virtual", "vethernet", "wsl", "hyper-v", "tun", "tap", "docker", "vbox", "loopback", "tailscale", "zerotier", "wireguard"} {
				if strings.Contains(name, bad) {
					score -= 80
					break
				}
			}
			cands = append(cands, cand{
				addr: address{
					IP:   s,
					Name: ifc.Name,
					URL:  fmt.Sprintf("http://%s:%d/?t=%s", s, a.port, a.token),
				},
				score: score,
			})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	out := make([]address, 0, len(cands))
	seen := map[string]bool{}
	for _, c := range cands {
		if seen[c.addr.IP] {
			continue
		}
		seen[c.addr.IP] = true
		out = append(out, c.addr)
	}
	return out
}

func (a *app) snapshot() (received, shared []fileItem, texts []textItem, phoneOnline bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	received = append([]fileItem{}, a.received...)
	shared = append([]fileItem{}, a.shared...)
	texts = append([]textItem{}, a.texts...)
	phoneOnline = !a.lastPhone.IsZero() && time.Since(a.lastPhone) < 15*time.Second
	return
}

func (a *app) currentRecvDir() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.recvDir
}

func (a *app) handleState(w http.ResponseWriter, r *http.Request) {
	received, shared, texts, online := a.snapshot()
	writeJSON(w, map[string]any{
		"version":     AppVersion,
		"addresses":   a.lanAddresses(),
		"received":    received,
		"shared":      shared,
		"texts":       texts,
		"recvDir":     a.currentRecvDir(),
		"phoneOnline": online,
	})
}

func (a *app) handlePhoneState(w http.ResponseWriter, r *http.Request) {
	_, shared, texts, _ := a.snapshot()
	writeJSON(w, map[string]any{"shared": shared, "texts": texts})
}

// saveUploads 把 multipart 里的文件流式存到 dir，返回存好的清单。
func saveUploads(r *http.Request, dir string) ([]fileItem, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, fmt.Errorf("没收到文件")
	}
	var saved []fileItem
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return saved, fmt.Errorf("传输中断了")
		}
		name := part.FileName()
		if name == "" {
			_, _ = io.Copy(io.Discard, part)
			continue
		}
		clean := sanitizeName(name)
		dst := uniquePath(dir, clean)
		tmp := dst + ".part"
		f, err := os.Create(tmp)
		if err != nil {
			return saved, fmt.Errorf("电脑上存不下，请检查磁盘空间")
		}
		n, copyErr := io.Copy(f, part)
		closeErr := f.Close()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(tmp)
			return saved, fmt.Errorf("传输中断了，这个文件没传完")
		}
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.Remove(tmp)
			return saved, fmt.Errorf("电脑上存不下，请检查磁盘空间")
		}
		saved = append(saved, fileItem{
			Name: filepath.Base(dst),
			Size: n,
			Time: time.Now().Format("15:04"),
			path: dst,
		})
	}
	if len(saved) == 0 {
		return nil, fmt.Errorf("没选文件")
	}
	return saved, nil
}

func (a *app) handlePhoneUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	saved, err := saveUploads(r, a.currentRecvDir())
	a.mu.Lock()
	a.received = append(saved, a.received...)
	a.mu.Unlock()
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "saved": len(saved)})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "saved": len(saved)})
}

func (a *app) handleShare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	saved, err := saveUploads(r, a.sharedDir)
	a.mu.Lock()
	for i := range saved {
		a.seq++
		saved[i].ID = strconv.Itoa(a.seq)
	}
	a.shared = append(saved, a.shared...)
	a.mu.Unlock()
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "saved": len(saved)})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "saved": len(saved)})
}

func (a *app) handleDownload(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/phone/download/")
	a.mu.Lock()
	var found *fileItem
	for i := range a.shared {
		if a.shared[i].ID == id {
			item := a.shared[i]
			found = &item
			break
		}
	}
	a.mu.Unlock()
	if found == nil {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(found.path)
	if err != nil {
		http.Error(w, "文件不在了，请在电脑上重新选一次", http.StatusGone)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "文件不在了，请在电脑上重新选一次", http.StatusGone)
		return
	}
	ctype := mime.TypeByExtension(filepath.Ext(found.Name))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": found.Name}))
	http.ServeContent(w, r, found.Name, st.ModTime(), f)
}

func (a *app) handleText(w http.ResponseWriter, r *http.Request, from string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "没收到文字"})
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "先写点东西"})
		return
	}
	if len([]rune(text)) > 5000 {
		text = string([]rune(text)[:5000])
	}
	a.mu.Lock()
	a.seq++
	a.texts = append([]textItem{{
		ID:   strconv.Itoa(a.seq),
		From: from,
		Text: text,
		Time: time.Now().Format("15:04"),
	}}, a.texts...)
	if len(a.texts) > 50 {
		a.texts = a.texts[:50]
	}
	a.mu.Unlock()
	writeJSON(w, map[string]any{"ok": true})
}

func (a *app) handleOpenFolder(w http.ResponseWriter, r *http.Request) {
	openFolder(a.currentRecvDir())
	writeJSON(w, map[string]any{"ok": true})
}

// handleOpenReceived 在电脑上用默认软件打开一个刚收到的文件。
// 只允许打开接收清单里的文件，名字对不上就拒绝。
func (a *app) handleOpenReceived(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "没说清打开哪个文件"})
		return
	}
	a.mu.Lock()
	var path string
	for _, f := range a.received {
		if f.Name == body.Name {
			path = f.path
			break
		}
	}
	a.mu.Unlock()
	if path == "" {
		// 软件重启后清单是空的，但文件还在接收文件夹里：只按纯文件名找。
		if body.Name == filepath.Base(body.Name) && body.Name != "" {
			candidate := filepath.Join(a.currentRecvDir(), body.Name)
			if _, err := os.Stat(candidate); err == nil {
				path = candidate
			}
		}
	}
	if path == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "这个文件不在了，点「打开接收文件夹」看看"})
		return
	}
	openFile(path)
	writeJSON(w, map[string]any{"ok": true})
}

// configPath 是记住保存文件夹位置的小文件，放在用户配置目录里。
func configPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "LinkGoTransfer", "config.json")
}

func loadRecvDir() string {
	path := configPath()
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var cfg struct {
		RecvDir string `json:"recvDir"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		return ""
	}
	return cfg.RecvDir
}

func saveRecvDir(dir string) {
	path := configPath()
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	data, _ := json.Marshal(map[string]string{"recvDir": dir})
	_ = os.WriteFile(path, data, 0o644)
}

// folderPicker 弹系统选文件夹窗口，测试时可替换。
var folderPicker = pickFolder

// handleChooseFolder 让用户自己选保存文件夹，选好记住，下次打开还是这里。
func (a *app) handleChooseFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	dir, err := folderPicker()
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "选文件夹的窗口没打开，再点一次试试"})
		return
	}
	if dir == "" {
		writeJSON(w, map[string]any{"ok": false, "cancelled": true})
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "这个文件夹用不了，换一个试试"})
		return
	}
	a.mu.Lock()
	a.recvDir = dir
	a.mu.Unlock()
	saveRecvDir(dir)
	writeJSON(w, map[string]any{"ok": true, "recvDir": dir})
}

// handleReceivedFile 把收到的文件直接发给电脑浏览器打开。
// 真机上用系统窗口打开照片/文件夹点了没反应，改走浏览器最稳：
// 照片、PDF 直接在新标签页里看，其他文件浏览器会下载。
func (a *app) handleReceivedFile(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	a.mu.Lock()
	var path string
	for _, f := range a.received {
		if f.Name == name {
			path = f.path
			break
		}
	}
	a.mu.Unlock()
	if path == "" && name != "" && name == filepath.Base(name) {
		candidate := filepath.Join(a.currentRecvDir(), name)
		if _, err := os.Stat(candidate); err == nil {
			path = candidate
		}
	}
	if path == "" {
		http.Error(w, "这个文件不在了", http.StatusNotFound)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "这个文件打不开", http.StatusGone)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "这个文件打不开", http.StatusGone)
		return
	}
	ctype := mime.TypeByExtension(filepath.Ext(name))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": name}))
	http.ServeContent(w, r, name, st.ModTime(), f)
}

// handleDeleteReceived 把收到的文件从电脑上删掉，并从清单里去掉。
func (a *app) handleDeleteReceived(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body); err != nil || body.Name == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "没说清删哪个文件"})
		return
	}
	a.mu.Lock()
	var path string
	kept := a.received[:0]
	for _, f := range a.received {
		if f.Name == body.Name && path == "" {
			path = f.path
			continue
		}
		kept = append(kept, f)
	}
	a.received = kept
	a.mu.Unlock()
	if path == "" && body.Name == filepath.Base(body.Name) {
		candidate := filepath.Join(a.currentRecvDir(), body.Name)
		if _, err := os.Stat(candidate); err == nil {
			path = candidate
		}
	}
	if path == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "这个文件已经不在了"})
		return
	}
	if err := os.Remove(path); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "没删掉，可能文件正打开着，关掉再删"})
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// handleDeleteShared 把发给手机的文件撤下来，手机上就看不到了。
func (a *app) handleDeleteShared(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body); err != nil || body.ID == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "没说清撤哪个文件"})
		return
	}
	a.mu.Lock()
	var path string
	kept := a.shared[:0]
	for _, f := range a.shared {
		if f.ID == body.ID && path == "" {
			path = f.path
			continue
		}
		kept = append(kept, f)
	}
	a.shared = kept
	a.mu.Unlock()
	if path != "" {
		_ = os.Remove(path)
	}
	writeJSON(w, map[string]any{"ok": true})
}

// handleDeleteReceivedBatch 一次删掉勾选的多个收到文件，或清空全部。
// 只删清单里有的文件；删不掉的（比如正打开着）留在清单里并报回来。
func (a *app) handleDeleteReceivedBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Names []string `json:"names"`
		All   bool     `json:"all"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "没说清删哪些文件"})
		return
	}
	want := make(map[string]bool, len(body.Names))
	for _, n := range body.Names {
		want[n] = true
	}
	if !body.All && len(want) == 0 {
		writeJSON(w, map[string]any{"ok": false, "error": "还没勾选要删的文件"})
		return
	}
	a.mu.Lock()
	var targets, kept []fileItem
	for _, f := range a.received {
		if body.All || want[f.Name] {
			targets = append(targets, f)
		} else {
			kept = append(kept, f)
		}
	}
	a.received = kept
	a.mu.Unlock()
	deleted := 0
	var failed []fileItem
	for _, f := range targets {
		if err := os.Remove(f.path); err != nil && !os.IsNotExist(err) {
			failed = append(failed, f)
			continue
		}
		deleted++
	}
	if len(failed) > 0 {
		a.mu.Lock()
		a.received = append(failed, a.received...)
		a.mu.Unlock()
		writeJSON(w, map[string]any{"ok": false, "deleted": deleted,
			"error": fmt.Sprintf("删了 %d 个，还有 %d 个没删掉，可能正打开着，关掉再删", deleted, len(failed))})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "deleted": deleted})
}

// handleDeleteSharedBatch 一次撤下勾选的多个发给手机的文件，或全部撤下。
func (a *app) handleDeleteSharedBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		IDs []string `json:"ids"`
		All bool     `json:"all"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "没说清撤哪些文件"})
		return
	}
	want := make(map[string]bool, len(body.IDs))
	for _, id := range body.IDs {
		want[id] = true
	}
	if !body.All && len(want) == 0 {
		writeJSON(w, map[string]any{"ok": false, "error": "还没勾选要撤下的文件"})
		return
	}
	a.mu.Lock()
	var targets, kept []fileItem
	for _, f := range a.shared {
		if body.All || want[f.ID] {
			targets = append(targets, f)
		} else {
			kept = append(kept, f)
		}
	}
	a.shared = kept
	a.mu.Unlock()
	for _, f := range targets {
		_ = os.Remove(f.path)
	}
	writeJSON(w, map[string]any{"ok": true, "deleted": len(targets)})
}

func (a *app) handleQuit(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"ok": true})
	go func() {
		time.Sleep(200 * time.Millisecond)
		os.Exit(0)
	}()
}

// sanitizeName 只留文件名本身，去掉路径和 Windows 不让用的字符。
func sanitizeName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	var b strings.Builder
	for _, ch := range name {
		if ch < 32 || strings.ContainsRune(`<>:"/|?*`, ch) {
			b.WriteRune('_')
		} else {
			b.WriteRune(ch)
		}
	}
	name = strings.Trim(b.String(), " .")
	if name == "" {
		name = "文件"
	}
	// 名字太长截断，保留扩展名。
	if runes := []rune(name); len(runes) > 120 {
		ext := filepath.Ext(name)
		extRunes := []rune(ext)
		if len(extRunes) > 20 {
			extRunes = nil
			ext = ""
		}
		name = string(runes[:120-len(extRunes)]) + ext
	}
	// Windows 保留名加下划线。
	base := strings.ToUpper(strings.TrimSuffix(name, filepath.Ext(name)))
	switch base {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		name = "_" + name
	}
	// 去掉看不见的字符，避免名字看着一样其实不同。
	name = strings.Map(func(ch rune) rune {
		if unicode.Is(unicode.Cf, ch) {
			return -1
		}
		return ch
	}, name)
	if strings.Trim(name, " .") == "" {
		name = "文件"
	}
	return name
}

func uniquePath(dir, name string) string {
	dst := filepath.Join(dir, name)
	if _, err := os.Stat(dst); os.IsNotExist(err) {
		return dst
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		dst = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(dst); os.IsNotExist(err) {
			return dst
		}
	}
}

// showInstance 请已运行的实例把独立窗口唤到前面；旧版没有这个接口返回 false。
func showInstance(port int) bool {
	client := &http.Client{Timeout: 800 * time.Millisecond}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/window/show", port))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (a *app) registerShow(show func()) {
	a.showMu.Lock()
	a.showWindow = show
	a.showMu.Unlock()
}

func (a *app) handleWindowShow(w http.ResponseWriter, r *http.Request) {
	a.showMu.Lock()
	show := a.showWindow
	a.showMu.Unlock()
	if show == nil {
		http.NotFound(w, r)
		return
	}
	show()
	writeJSON(w, map[string]any{"ok": true})
}

// handleDeleteText 删除一条文字（手机发来的或电脑发的），或清空全部文字。
func (a *app) handleDeleteText(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		ID  string `json:"id"`
		All bool   `json:"all"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "没收到要删哪条"})
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if body.All {
		n := len(a.texts)
		a.texts = nil
		writeJSON(w, map[string]any{"ok": true, "deleted": n})
		return
	}
	for i, t := range a.texts {
		if t.ID == body.ID {
			a.texts = append(a.texts[:i], a.texts[i+1:]...)
			writeJSON(w, map[string]any{"ok": true, "deleted": 1})
			return
		}
	}
	writeJSON(w, map[string]any{"ok": false, "error": "这条文字已经不在了"})
}
