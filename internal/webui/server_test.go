package webui

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/leemikepop/avd-kernelsu-x86_64/internal/flow"
	"github.com/leemikepop/avd-kernelsu-x86_64/internal/patch"
	"github.com/leemikepop/avd-kernelsu-x86_64/internal/release"
	"github.com/leemikepop/avd-kernelsu-x86_64/internal/sdk"
)

func newTestServer() (*Server, http.Handler) {
	s := New("test", io.Discard)
	s.addr = "127.0.0.1:43210"
	return s, s.Handler()
}

func do(h http.Handler, method, target, host string, hdr map[string]string, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Host = host
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestTokenExchange(t *testing.T) {
	s, h := newTestServer()
	if w := do(h, "GET", "/?t=wrong", s.addr, nil, ""); w.Code != http.StatusForbidden {
		t.Fatalf("wrong token: %d", w.Code)
	}
	w := do(h, "GET", "/?t="+s.Token(), s.addr, nil, "")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("token: %d", w.Code)
	}
	c := w.Result().Cookies()
	if len(c) != 1 || c[0].Value != s.Token() || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie: %+v", c)
	}
	if w := do(h, "GET", "/", s.addr, nil, ""); w.Code != http.StatusForbidden {
		t.Fatalf("page without cookie: %d", w.Code)
	}
	w = do(h, "GET", "/", s.addr, map[string]string{"Cookie": cookieName + "=" + s.Token()}, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "avd-ksu") {
		t.Fatalf("page with cookie: %d", w.Code)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("CSP %q", csp)
	}
}

func TestGuard(t *testing.T) {
	s, h := newTestServer()
	ck := cookieName + "=" + s.Token()
	json := "application/json"
	cases := []struct {
		name   string
		method string
		host   string
		hdr    map[string]string
		want   int
	}{
		{"ok", "GET", s.addr, map[string]string{"Cookie": ck}, http.StatusOK},
		{"localhost ok", "GET", "localhost:43210", map[string]string{"Cookie": ck}, http.StatusOK},
		{"no cookie", "GET", s.addr, nil, http.StatusForbidden},
		{"rebinding host", "GET", "evil.example:43210", map[string]string{"Cookie": ck}, http.StatusForbidden},
		{"foreign origin", "POST", s.addr, map[string]string{"Cookie": ck, "Origin": "http://evil.example", "Content-Type": json}, http.StatusForbidden},
		{"form post", "POST", s.addr, map[string]string{"Cookie": ck, "Content-Type": "application/x-www-form-urlencoded"}, http.StatusUnsupportedMediaType},
		{"same origin post", "POST", s.addr, map[string]string{"Cookie": ck, "Origin": "http://" + s.addr, "Content-Type": json}, http.StatusOK},
	}
	for _, c := range cases {
		path := "/api/info"
		if c.method == "POST" {
			path = "/api/cancel"
		}
		if w := do(h, c.method, path, c.host, c.hdr, "{}"); w.Code != c.want {
			t.Errorf("%s: got %d, want %d (%s)", c.name, w.Code, c.want, strings.TrimSpace(w.Body.String()))
		}
	}
}

func TestEventsIdle(t *testing.T) {
	s, h := newTestServer()
	w := do(h, "GET", "/api/events", s.addr, map[string]string{"Cookie": cookieName + "=" + s.Token()}, "")
	if !strings.Contains(w.Body.String(), "event: idle") {
		t.Fatalf("got %q", w.Body.String())
	}
}

func TestJobLogLines(t *testing.T) {
	j := newJob(flowOptions())
	j.Write([]byte("a\r\nb"))
	j.Write([]byte("c\nd\n"))
	var lines []string
	for _, m := range j.msgs {
		lines = append(lines, m.Line)
	}
	if strings.Join(lines, "|") != "a|bc|d" {
		t.Fatalf("lines %q", lines)
	}
}

func flowOptions() flow.Options { return flow.Options{AVD: "x"} }

func writeTestARM64Kernel(t *testing.T, path, banner string) {
	t.Helper()
	d := make([]byte, 0x2000)
	copy(d[56:60], "ARM\x64")
	copy(d[0x400:], banner+"\x00")
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write(d)
	w.Close()
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestARM64APIAVDsAndVersions(t *testing.T) {
	root := t.TempDir()
	sdkDir := filepath.Join(root, "sdk")
	avdHome := filepath.Join(root, "avd")
	t.Setenv("ANDROID_SDK_ROOT", sdkDir)
	t.Setenv("ANDROID_AVD_HOME", avdHome)
	t.Setenv("AVD_KSU_DATA", filepath.Join(root, "data"))

	img36 := filepath.Join(sdkDir, "system-images", "android-36", "google_apis_playstore", "arm64-v8a")
	img37 := filepath.Join(sdkDir, "system-images", "android-37.0", "google_apis_playstore_ps16k", "arm64-v8a")
	os.MkdirAll(img36, 0o755)
	os.MkdirAll(img37, 0o755)
	writeTestARM64Kernel(t, filepath.Join(img36, "kernel-ranchu"), "Linux version 6.6.66-android15-8-gb66429556fb8-ab13070261-4k (kleaf)")
	writeTestARM64Kernel(t, filepath.Join(img37, "kernel-ranchu"), "Linux version 6.12.58-android16-6-gccafb60de224-ab14828483 (kleaf)")
	os.WriteFile(filepath.Join(img36, "ramdisk.img"), []byte("stock"), 0o644)
	os.WriteFile(filepath.Join(img37, "ramdisk.img"), []byte("stock"), 0o644)
	os.WriteFile(filepath.Join(img37, "source.properties"), []byte("SystemImage.TagId=google_apis_playstore,page_size_16kb\n"), 0o644)

	mkAVD := func(name, sysdir string) {
		os.MkdirAll(filepath.Join(avdHome, name+".avd"), 0o755)
		os.WriteFile(filepath.Join(avdHome, name+".ini"), []byte("path="+filepath.Join(avdHome, name+".avd")+"\n"), 0o644)
		os.WriteFile(filepath.Join(avdHome, name+".avd", "config.ini"),
			[]byte("abi.type=arm64-v8a\nhw.cpu.arch=arm64\nimage.sysdir.1="+sysdir+"\n"), 0o644)
	}
	mkAVD("AVD16", "system-images/android-36/google_apis_playstore/arm64-v8a/")
	mkAVD("AVD17_16K", "system-images/android-37.0/google_apis_playstore_ps16k/arm64-v8a/")

	triple, ext := patch.HostTriple()
	hostKsud := "ksud-" + triple + ext
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			w.Write([]byte("[]"))
			return
		}
		switch r.URL.Path {
		case "/repos/tiann/KernelSU/releases":
			json.NewEncoder(w).Encode([]map[string]any{{
				"tag_name": "v3.3.2",
				"assets": []map[string]string{
					{"name": hostKsud},
					{"name": "ksuinit-aarch64"},
					{"name": "lkm-aarch64-android15-6.6_kernelsu.ko"},
					{"name": "lkm-aarch64-android16-6.12_kernelsu.ko"},
					{"name": "KernelSU_v3.3.2_32767-release.apk"},
				},
			}})
		case "/repos/KernelSU-Next/KernelSU-Next/releases":
			json.NewEncoder(w).Encode([]map[string]any{{
				"tag_name": "v3.4.2",
				"assets": []map[string]string{
					{"name": hostKsud},
					{"name": "aarch64_android15-6.6_kernelsu.ko"},
					{"name": "aarch64_android16-6.12_kernelsu.ko"},
					{"name": "KernelSU_Next_v3.4.2_33355-release.apk"},
				},
			}})
		case "/repos/" + release.Repo + "/releases":
			// Upstream repo has x86_64-only kernelsu-next-susfs releases so far.
			json.NewEncoder(w).Encode([]map[string]any{{
				"tag_name":   "kernelsu-next-susfs-v3.4.2-111-g4d58e755",
				"prerelease": true,
				"assets": []map[string]string{
					{"name": "avd-targets.json"},
					{"name": "susfs_guard_lkm_avd-x86_64-v3.4.2-111-g4d58e755.zip"},
				},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()
	oldAPI := release.APIBase
	release.APIBase = gh.URL
	defer func() { release.APIBase = oldAPI }()

	s, h := newTestServer()
	hdr := map[string]string{"Cookie": cookieName + "=" + s.Token()}

	// Versions for kernelsu on arm64-only host come from tiann/KernelSU.
	w := do(h, "GET", "/api/versions?variant=kernelsu", s.addr, hdr, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"v3.3.2"`) {
		t.Fatalf("versions(kernelsu): %d %s", w.Code, w.Body.String())
	}
	// kernelsu-next-susfs on arm64-only host returns empty list without 502 error.
	w = do(h, "GET", "/api/versions?variant=kernelsu-next-susfs", s.addr, hdr, "")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("versions(susfs): %d %s", w.Code, w.Body.String())
	}

	// Both 4KB and 16KB arm64 AVDs are supported under kernelsu.
	w = do(h, "GET", "/api/avds?variant=kernelsu", s.addr, hdr, "")
	var rows []AVDInfo
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %+v", rows)
	}
	if rows[0].Arch != sdk.ArchARM64 || rows[0].Target != "arm64-android15-6.6" || rows[0].Problems != "" {
		t.Fatalf("AVD16 under kernelsu: %+v", rows[0])
	}
	if rows[1].Arch != sdk.ArchARM64 || !rows[1].Page16K || rows[1].Target != "arm64-android16-6.12" || rows[1].Problems != "" {
		t.Fatalf("AVD17_16K under kernelsu: %+v", rows[1])
	}

	// Under kernelsu-next, 4KB arm64 is supported while 16KB arm64 reports a clear problem.
	w = do(h, "GET", "/api/avds?variant=kernelsu-next", s.addr, hdr, "")
	rows = nil
	json.Unmarshal(w.Body.Bytes(), &rows)
	if rows[0].Target != "arm64-android15-6.6" || rows[0].Problems != "" {
		t.Fatalf("AVD16 under kernelsu-next: %+v", rows[0])
	}
	if !strings.Contains(rows[1].Problems, "16 KB") {
		t.Fatalf("AVD17_16K under kernelsu-next should flag 16 KB problem, got %+v", rows[1])
	}

	// Under kernelsu-next-susfs when the repo has no arm64 SUSFS release yet, arm64 AVDs report that clearly.
	w = do(h, "GET", "/api/avds?variant=kernelsu-next-susfs", s.addr, hdr, "")
	rows = nil
	json.Unmarshal(w.Body.Bytes(), &rows)
	if !strings.Contains(rows[0].Problems, "no arm64") {
		t.Fatalf("AVD16 under susfs without arm64 release should report a clear problem, got %+v", rows[0])
	}

	// With a local arm64 SUSFS --assets-dir (including 16 KB ksud), both 4KB and 16KB arm64 AVDs are supported.
	ver := "v3.4.2-112-gaabbccdd"
	assetsDir := t.TempDir()
	os.WriteFile(filepath.Join(assetsDir, "ksud-kernelsu-next-susfs-"+ver+"-"+triple+ext), []byte("ksud"), 0o755)
	os.WriteFile(filepath.Join(assetsDir, patch.AndroidKsudFor(release.SusfsVariant, sdk.ArchARM64, ver)), []byte("ksud16k"), 0o755)
	os.WriteFile(filepath.Join(assetsDir, "susfs_guard_lkm_avd-aarch64-"+ver+".zip"), []byte("zip"), 0o644)
	os.WriteFile(filepath.Join(assetsDir, "avd-targets-arm64.json"), []byte(`{
		"targets": [
			{"id":"arm64-a16-api36.0-6.6","arch":"aarch64","kmi":"android15-6.6","build_id":"13070261","kernel_release":"6.6.66-android15-8-gb66429556fb8-ab13070261-4k"},
			{"id":"arm64-a17-api37.0-16k-6.12","arch":"aarch64","kmi":"android16-6.12","build_id":"14828483","kernel_release":"6.12.58-android16-6-gccafb60de224-ab14828483"}
		]
	}`), 0o644)
	sLocal, hLocal := newTestServer()
	sLocal.AssetsDir = assetsDir
	hdrLocal := map[string]string{"Cookie": cookieName + "=" + sLocal.Token()}
	w = do(hLocal, "GET", "/api/versions?variant=kernelsu-next-susfs", sLocal.addr, hdrLocal, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), ver) {
		t.Fatalf("local versions(susfs): %d %s", w.Code, w.Body.String())
	}
	w = do(hLocal, "GET", "/api/avds?variant=kernelsu-next-susfs", sLocal.addr, hdrLocal, "")
	rows = nil
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Target != "arm64-a16-api36.0-6.6" || rows[0].Problems != "" {
		t.Fatalf("AVD16 under local arm64 susfs: %+v", rows)
	}
	if rows[1].Target != "arm64-a17-api37.0-16k-6.12" || rows[1].Problems != "" {
		t.Fatalf("AVD17_16K under local arm64 susfs: %+v", rows[1])
	}
}
