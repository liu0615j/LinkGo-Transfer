package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"照片.jpg":             "照片.jpg",
		"../../etc/passwd":   "passwd",
		`C:\Users\x\a:b.txt`: "a_b.txt",
		"  .hidden ":         "hidden",
		"":                   "文件",
		"CON.txt":            "_CON.txt",
		"a<b>c?.png":         "a_b_c_.png",
	}
	for in, want := range cases {
		if got := sanitizeName(in); got != want {
			t.Errorf("sanitizeName(%q)=%q want %q", in, got, want)
		}
	}
	long := strings.Repeat("长", 200) + ".jpg"
	if got := sanitizeName(long); len([]rune(got)) > 120 || !strings.HasSuffix(got, ".jpg") {
		t.Errorf("long name not truncated well: %q", got)
	}
}

func TestUniquePath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := filepath.Base(uniquePath(dir, "a.txt")); got != "a (1).txt" {
		t.Errorf("got %q", got)
	}
	if got := filepath.Base(uniquePath(dir, "b.txt")); got != "b.txt" {
		t.Errorf("got %q", got)
	}
}

func newTestApp(t *testing.T) *app {
	t.Helper()
	return &app{
		token:     "testtoken123",
		port:      18769,
		recvDir:   t.TempDir(),
		sharedDir: t.TempDir(),
	}
}

func multipartBody(t *testing.T, files map[string]string) (*bytes.Buffer, string) {
	t.Helper()
	buf := &bytes.Buffer{}
	mw := multipart.NewWriter(buf)
	for name, content := range files {
		w, err := mw.CreateFormFile("file", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf, mw.FormDataContentType()
}

func TestPhoneUploadAndToken(t *testing.T) {
	a := newTestApp(t)
	srv := httptest.NewServer(a.routes())
	defer srv.Close()

	// 没 token 不能传。
	body, ctype := multipartBody(t, map[string]string{"照片.jpg": "hello"})
	resp, err := http.Post(srv.URL+"/api/phone/upload", ctype, body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("no token: status %d", resp.StatusCode)
	}

	// 有 token 能传，文件落到接收目录，内容一致。
	body, ctype = multipartBody(t, map[string]string{"照片.jpg": "hello-photo", "文档.pdf": "pdf-bytes"})
	resp, err = http.Post(srv.URL+"/api/phone/upload?t=testtoken123", ctype, body)
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		OK    bool `json:"ok"`
		Saved int  `json:"saved"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !r.OK || r.Saved != 2 {
		t.Fatalf("upload result %+v", r)
	}
	data, err := os.ReadFile(filepath.Join(a.recvDir, "照片.jpg"))
	if err != nil || string(data) != "hello-photo" {
		t.Fatalf("saved photo: %q %v", data, err)
	}

	// 同名再传不覆盖，变成 (1)。
	body, ctype = multipartBody(t, map[string]string{"照片.jpg": "second"})
	resp, err = http.Post(srv.URL+"/api/phone/upload?t=testtoken123", ctype, body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	data, err = os.ReadFile(filepath.Join(a.recvDir, "照片 (1).jpg"))
	if err != nil || string(data) != "second" {
		t.Fatalf("second photo: %q %v", data, err)
	}
	data, _ = os.ReadFile(filepath.Join(a.recvDir, "照片.jpg"))
	if string(data) != "hello-photo" {
		t.Fatalf("first photo overwritten: %q", data)
	}
}

func TestShareAndDownload(t *testing.T) {
	a := newTestApp(t)
	srv := httptest.NewServer(a.routes())
	defer srv.Close()

	body, ctype := multipartBody(t, map[string]string{"给手机的 文件.txt": "from-pc"})
	resp, err := http.Post(srv.URL+"/api/share", ctype, body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// 手机端状态能看到，下载内容一致。
	resp, err = http.Get(srv.URL + "/api/phone/state?t=testtoken123")
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Shared []fileItem `json:"shared"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(st.Shared) != 1 || st.Shared[0].ID == "" {
		t.Fatalf("shared %+v", st.Shared)
	}
	resp, err = http.Get(srv.URL + "/api/phone/download/" + st.Shared[0].ID + "?t=testtoken123")
	if err != nil {
		t.Fatal(err)
	}
	buf := &bytes.Buffer{}
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if buf.String() != "from-pc" {
		t.Fatalf("download %q", buf.String())
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Fatalf("content-disposition %q", cd)
	}

	// 没 token 下载不了。
	resp, err = http.Get(srv.URL + "/api/phone/download/" + st.Shared[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("download no token: %d", resp.StatusCode)
	}
}

func TestTextBothWays(t *testing.T) {
	a := newTestApp(t)
	srv := httptest.NewServer(a.routes())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/api/text", "application/json", strings.NewReader(`{"text":"https://example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp, err = http.Post(srv.URL+"/api/phone/text?t=testtoken123", "application/json", strings.NewReader(`{"text":"手机发的"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	resp, err = http.Get(srv.URL + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Texts []textItem `json:"texts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(st.Texts) != 2 || st.Texts[0].From != "phone" || st.Texts[1].From != "pc" {
		t.Fatalf("texts %+v", st.Texts)
	}
}

func TestRootPages(t *testing.T) {
	a := newTestApp(t)
	srv := httptest.NewServer(a.routes())
	defer srv.Close()

	// 本机打开是电脑面板。
	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	buf := &bytes.Buffer{}
	_, _ = buf.ReadFrom(resp.Body)
	resp.Body.Close()
	if !strings.Contains(buf.String(), "手机扫这个码") {
		t.Fatal("panel not served on loopback")
	}
	for _, want := range []string{"删除选中的", "清空全部", "撤下选中的", "全部撤下", "data-recvcheck", "data-sharedcheck"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("panel missing %q", want)
		}
	}
}

func TestOpenReceivedRejectsUnknown(t *testing.T) {
	a := newTestApp(t)
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	for _, name := range []string{"不存在.jpg", "../secret.txt", ""} {
		body := strings.NewReader(`{"name":` + strconv.Quote(name) + `}`)
		resp, err := http.Post(srv.URL+"/api/open-received", "application/json", body)
		if err != nil {
			t.Fatal(err)
		}
		var r struct {
			OK bool `json:"ok"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if r.OK {
			t.Fatalf("open-received %q should fail", name)
		}
	}
}

func TestChooseFolderRemembers(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	a := newTestApp(t)
	want := filepath.Join(t.TempDir(), "我的照片")
	old := folderPicker
	folderPicker = func() (string, error) { return want, nil }
	defer func() { folderPicker = old }()

	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/api/choose-folder", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		OK      bool   `json:"ok"`
		RecvDir string `json:"recvDir"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !r.OK || r.RecvDir != want {
		t.Fatalf("choose folder %+v want %q", r, want)
	}
	if a.currentRecvDir() != want {
		t.Fatalf("recvDir %q", a.currentRecvDir())
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("folder not created: %v", err)
	}
	if got := loadRecvDir(); got != want {
		t.Fatalf("remembered %q want %q", got, want)
	}
}

func TestReceivedFileServesInline(t *testing.T) {
	a := newTestApp(t)
	if err := os.WriteFile(filepath.Join(a.recvDir, "照片.jpg"), []byte("jpeg-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/received-file?name=" + url.QueryEscape("照片.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	buf := &bytes.Buffer{}
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if buf.String() != "jpeg-bytes" {
		t.Fatalf("body %q", buf.String())
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "inline") {
		t.Fatalf("content-disposition %q", cd)
	}
	resp, err = http.Get(srv.URL + "/api/received-file?name=" + url.QueryEscape("../secret"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("traversal status %d", resp.StatusCode)
	}
}

func TestDeleteReceivedAndShared(t *testing.T) {
	a := newTestApp(t)
	srv := httptest.NewServer(a.routes())
	defer srv.Close()

	body, ctype := multipartBody(t, map[string]string{"要删的.jpg": "x"})
	resp, err := http.Post(srv.URL+"/api/phone/upload?t=testtoken123", ctype, body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, err := os.Stat(filepath.Join(a.recvDir, "要删的.jpg")); err != nil {
		t.Fatal(err)
	}
	resp, err = http.Post(srv.URL+"/api/delete-received", "application/json", strings.NewReader(`{"name":"要删的.jpg"}`))
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		OK bool `json:"ok"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !r.OK {
		t.Fatal("delete received not ok")
	}
	if _, err := os.Stat(filepath.Join(a.recvDir, "要删的.jpg")); !os.IsNotExist(err) {
		t.Fatalf("file still there: %v", err)
	}
	received, _, _, _ := a.snapshot()
	if len(received) != 0 {
		t.Fatalf("received list %+v", received)
	}

	body, ctype = multipartBody(t, map[string]string{"给手机.txt": "y"})
	resp, err = http.Post(srv.URL+"/api/share", ctype, body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_, shared, _, _ := a.snapshot()
	if len(shared) != 1 {
		t.Fatalf("shared %+v", shared)
	}
	resp, err = http.Post(srv.URL+"/api/delete-shared", "application/json", strings.NewReader(`{"id":"`+shared[0].ID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_, shared, _, _ = a.snapshot()
	if len(shared) != 0 {
		t.Fatalf("shared after delete %+v", shared)
	}
}

func TestDeleteBatchReceivedAndShared(t *testing.T) {
	a := newTestApp(t)
	srv := httptest.NewServer(a.routes())
	defer srv.Close()

	post := func(path, body string) (bool, int) {
		t.Helper()
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var r struct {
			OK      bool `json:"ok"`
			Deleted int  `json:"deleted"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
			t.Fatal(err)
		}
		return r.OK, r.Deleted
	}

	// 手机传 3 个文件过来，勾选删 2 个，再清空剩下的 1 个。
	body, ctype := multipartBody(t, map[string]string{"一.jpg": "1", "二.jpg": "2", "三.jpg": "3"})
	resp, err := http.Post(srv.URL+"/api/phone/upload?t=testtoken123", ctype, body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if ok, _ := post("/api/delete-received-batch", `{"names":[]}`); ok {
		t.Fatal("empty selection should fail")
	}
	ok, deleted := post("/api/delete-received-batch", `{"names":["一.jpg","三.jpg"]}`)
	if !ok || deleted != 2 {
		t.Fatalf("batch delete ok=%v deleted=%d", ok, deleted)
	}
	for _, gone := range []string{"一.jpg", "三.jpg"} {
		if _, err := os.Stat(filepath.Join(a.recvDir, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s still there: %v", gone, err)
		}
	}
	if _, err := os.Stat(filepath.Join(a.recvDir, "二.jpg")); err != nil {
		t.Fatalf("二.jpg should stay: %v", err)
	}
	received, _, _, _ := a.snapshot()
	if len(received) != 1 || received[0].Name != "二.jpg" {
		t.Fatalf("received after batch %+v", received)
	}
	ok, deleted = post("/api/delete-received-batch", `{"all":true}`)
	if !ok || deleted != 1 {
		t.Fatalf("clear all ok=%v deleted=%d", ok, deleted)
	}
	if _, err := os.Stat(filepath.Join(a.recvDir, "二.jpg")); !os.IsNotExist(err) {
		t.Fatalf("二.jpg still there: %v", err)
	}
	received, _, _, _ = a.snapshot()
	if len(received) != 0 {
		t.Fatalf("received after clear %+v", received)
	}

	// 电脑发 3 个给手机，勾选撤 1 个，再全部撤下。
	body, ctype = multipartBody(t, map[string]string{"甲.txt": "a", "乙.txt": "b", "丙.txt": "c"})
	resp, err = http.Post(srv.URL+"/api/share", ctype, body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_, shared, _, _ := a.snapshot()
	if len(shared) != 3 {
		t.Fatalf("shared %+v", shared)
	}
	ok, deleted = post("/api/delete-shared-batch", `{"ids":["`+shared[0].ID+`"]}`)
	if !ok || deleted != 1 {
		t.Fatalf("batch unshare ok=%v deleted=%d", ok, deleted)
	}
	_, shared, _, _ = a.snapshot()
	if len(shared) != 2 {
		t.Fatalf("shared after batch %+v", shared)
	}
	ok, deleted = post("/api/delete-shared-batch", `{"all":true}`)
	if !ok || deleted != 2 {
		t.Fatalf("unshare all ok=%v deleted=%d", ok, deleted)
	}
	_, shared, _, _ = a.snapshot()
	if len(shared) != 0 {
		t.Fatalf("shared after clear %+v", shared)
	}
}

func TestDeleteText(t *testing.T) {
	a := newTestApp(t)
	srv := httptest.NewServer(a.routes())
	defer srv.Close()
	for _, txt := range []string{"第一条", "第二条"} {
		resp, err := http.Post(srv.URL+"/api/text", "application/json",
			strings.NewReader(`{"text":"`+txt+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	_, _, texts, _ := a.snapshot()
	if len(texts) != 2 {
		t.Fatalf("应有 2 条文字, got %d", len(texts))
	}
	resp, err := http.Post(srv.URL+"/api/delete-text", "application/json",
		strings.NewReader(`{"id":"`+texts[0].ID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_, _, texts, _ = a.snapshot()
	if len(texts) != 1 || texts[0].Text != "第一条" {
		t.Fatalf("删一条后应剩第一条, got %+v", texts)
	}
	resp, err = http.Post(srv.URL+"/api/delete-text", "application/json",
		strings.NewReader(`{"all":true}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_, _, texts, _ = a.snapshot()
	if len(texts) != 0 {
		t.Fatalf("清空后应为 0 条, got %d", len(texts))
	}
}
