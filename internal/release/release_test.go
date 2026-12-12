package release

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/leemikepop/avd-kernelsu-x86_64/internal/sdk"
)

func TestVersionKeyOrder(t *testing.T) {
	ordered := []string{"v3.3.0", "v3.3.1", "v3.4.2", "v3.4.2-110-g2eed7e95", "v3.4.2-111-g4d58e755", "v3.10.0"}
	for i := 1; i < len(ordered); i++ {
		if compareKeys(VersionKey(ordered[i-1]), VersionKey(ordered[i])) >= 0 {
			t.Errorf("%s should sort before %s", ordered[i-1], ordered[i])
		}
	}
	if got := VersionKey("v3.4.2-111-g4d58e755"); fmt.Sprint(got) != "[3 4 2 111 -1]" {
		t.Errorf("VersionKey = %v", got)
	}
}

type fakeAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

type fakeRel struct {
	Tag    string      `json:"tag_name"`
	Pre    bool        `json:"prerelease"`
	Dr     bool        `json:"draft"`
	Assets []fakeAsset `json:"assets,omitempty"`
}

func serveReleases(t *testing.T, rels []fakeRel) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			w.Write([]byte("[]"))
			return
		}
		json.NewEncoder(w).Encode(rels)
	}))
	t.Cleanup(srv.Close)
	old := APIBase
	APIBase = srv.URL
	t.Cleanup(func() { APIBase = old })
}

func TestFind(t *testing.T) {
	serveReleases(t, []fakeRel{
		{Tag: "kernelsu-next-susfs-v3.4.2-110-g2eed7e95", Pre: true},
		{Tag: "kernelsu-next-susfs-v3.4.2-111-g4d58e755", Pre: true},
		{Tag: "kernelsu-next-v3.4.2"},
		{Tag: "kernelsu-next-v3.4.3", Dr: true},
		{Tag: "kernelsu-v3.3.1"},
		{Tag: "kernelsu-v3.4.0-rc1", Pre: true},
		{Tag: "KernelSU-v3.2.0", Pre: true},
	})
	cases := []struct{ variant, version, want string }{
		{"kernelsu", "", "kernelsu-v3.3.1"},                                     // stable wins over a newer prerelease
		{"kernelsu-next", "", "kernelsu-next-v3.4.2"},                           // drafts are skipped
		{"kernelsu-next-susfs", "", "kernelsu-next-susfs-v3.4.2-111-g4d58e755"}, // only prereleases
		{"kernelsu-next-susfs", "v3.4.2-110-g2eed7e95", "kernelsu-next-susfs-v3.4.2-110-g2eed7e95"},
	}
	for _, c := range cases {
		r, err := Find(c.variant, c.version)
		if err != nil || r.TagName != c.want {
			t.Errorf("Find(%s, %q) = %v, %v; want %s", c.variant, c.version, r, err, c.want)
		}
	}
	// "kernelsu-" must not match a "kernelsu-next-..." tag.
	if _, err := Find("kernelsu", "v3.4.2"); err == nil {
		t.Error("kernelsu v3.4.2 must not match kernelsu-next-v3.4.2")
	}
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestAssetsCacheAndHash(t *testing.T) {
	good := []byte("the real ksuinit")
	var hits = map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits[r.URL.Path]++
		switch r.URL.Path {
		case "/SHA256SUMS":
			fmt.Fprintf(w, "%s  ksuinit\n%s *other\n", sum(good), sum([]byte("x")))
		case "/ksuinit":
			w.Write(good)
		case "/bad":
			w.Write([]byte("tampered"))
		}
	}))
	defer srv.Close()
	t.Setenv("AVD_KSU_CACHE", t.TempDir())
	a := &Assets{Variant: "kernelsu", Version: "v1", files: map[string]string{
		"SHA256SUMS": srv.URL + "/SHA256SUMS", "ksuinit": srv.URL + "/ksuinit", "other": srv.URL + "/bad"},
		sums: map[string]string{}, log: os.Stderr}
	p, err := a.get("SHA256SUMS", true)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Fields(line)
		a.sums[strings.TrimPrefix(f[1], "*")] = f[0]
	}
	if a.sums["other"] == "" {
		t.Fatal("a '*name' entry should be read without its star")
	}
	// First Get downloads, second uses the cache.
	for i := 0; i < 2; i++ {
		if _, err := a.Get("ksuinit"); err != nil {
			t.Fatal(err)
		}
	}
	if hits["/ksuinit"] != 1 {
		t.Fatalf("ksuinit downloaded %d times, want 1", hits["/ksuinit"])
	}
	// A cached copy from an earlier publish is fetched again once.
	cached := filepath.Join(CacheDir(), "kernelsu", "v1", "ksuinit")
	os.WriteFile(cached, []byte("stale"), 0o644)
	if _, err := a.Get("ksuinit"); err != nil || hits["/ksuinit"] != 2 {
		t.Fatalf("stale cache: err=%v hits=%d", err, hits["/ksuinit"])
	}
	// A mismatch after download is an error and leaves no file behind.
	if _, err := a.Get("other"); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("want mismatch, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(CacheDir(), "kernelsu", "v1", "other")); err == nil {
		t.Fatal("mismatching download should be removed")
	}
	if _, err := a.Get("missing"); err == nil {
		t.Fatal("unknown asset should fail")
	}
}

func TestFindForARM64(t *testing.T) {
	for _, v := range Variants {
		if !SupportsArch(v, sdk.ArchARM64) {
			t.Fatalf("%s should support arm64", v)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			w.Write([]byte("[]"))
			return
		}
		switch r.URL.Path {
		case "/repos/tiann/KernelSU/releases":
			json.NewEncoder(w).Encode([]fakeRel{
				{Tag: "v3.3.2", Assets: []fakeAsset{{Name: "ksud-aarch64-apple-darwin"}, {Name: "lkm-aarch64-android15-6.6_kernelsu.ko"}}},
				{Tag: "v3.2.1", Assets: []fakeAsset{{Name: "ksud-aarch64-apple-darwin"}, {Name: "android15-6.6_kernelsu.ko"}}}, // < v3.3.0 (no --ramdisk): skipped
				{Tag: "v3.2.5", Assets: []fakeAsset{{Name: "android15-6.6_kernelsu.ko"}}},                                     // no host ksud: skipped
			})
		case "/repos/KernelSU-Next/KernelSU-Next/releases":
			json.NewEncoder(w).Encode([]fakeRel{
				{Tag: "v3.4.2", Assets: []fakeAsset{{Name: "ksud-aarch64-apple-darwin"}, {Name: "aarch64_android15-6.6_kernelsu.ko"}}},
				{Tag: "v3.3.0", Assets: []fakeAsset{{Name: "ksud-aarch64-apple-darwin"}, {Name: "android15-6.6_kernelsu.ko"}}}, // < v3.4.0: skipped
			})
		case "/repos/" + Repo + "/releases":
			json.NewEncoder(w).Encode([]fakeRel{
				{Tag: "kernelsu-next-susfs-v3.4.2-112-gaabbccdd", Pre: true, Assets: []fakeAsset{
					{Name: "avd-targets-arm64.json"},
					{Name: "susfs_guard_lkm_avd-aarch64-v3.4.2-112-gaabbccdd.zip"},
				}},
				{Tag: "kernelsu-next-susfs-v3.4.2-111-g4d58e755", Pre: true, Assets: []fakeAsset{
					{Name: "avd-targets.json"},
					{Name: "susfs_guard_lkm_avd-x86_64-v3.4.2-111-g4d58e755.zip"},
				}}, // x86_64-only: skipped for arm64
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old := APIBase
	APIBase = srv.URL
	defer func() { APIBase = old }()

	rels, err := ListFor("kernelsu", sdk.ArchARM64)
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 1 || rels[0].TagName != "v3.3.2" {
		t.Fatalf("kernelsu arm64 list = %+v, want only v3.3.2", rels)
	}
	nextRels, err := ListFor("kernelsu-next", sdk.ArchARM64)
	if err != nil || len(nextRels) != 1 || nextRels[0].TagName != "v3.4.2" {
		t.Fatalf("kernelsu-next arm64 list = %+v, %v; want only v3.4.2", nextRels, err)
	}
	r, err := FindFor("kernelsu-next", sdk.ArchARM64, "")
	if err != nil || r.VersionFor("kernelsu-next", sdk.ArchARM64) != "v3.4.2" {
		t.Fatalf("kernelsu-next arm64 find = %+v, %v", r, err)
	}
	susfsRels, err := ListFor(SusfsVariant, sdk.ArchARM64)
	if err != nil || len(susfsRels) != 1 || susfsRels[0].VersionFor(SusfsVariant, sdk.ArchARM64) != "v3.4.2-112-gaabbccdd" {
		t.Fatalf("kernelsu-next-susfs arm64 list = %+v, %v", susfsRels, err)
	}
	sr, err := FindFor(SusfsVariant, sdk.ArchARM64, "")
	if err != nil || sr.VersionFor(SusfsVariant, sdk.ArchARM64) != "v3.4.2-112-gaabbccdd" {
		t.Fatalf("kernelsu-next-susfs arm64 find = %+v, %v", sr, err)
	}
}

func TestLocalAssets(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{
		"ksud-kernelsu-next-susfs-v3.4.2-111-g4d58e755-x86_64-pc-windows-gnu.exe",
		"ksuinit-x86_64-kernelsu-next-susfs-v3.4.2-111-g4d58e755",
	} {
		os.WriteFile(filepath.Join(dir, n), []byte(n), 0o644)
	}
	a, err := Open("kernelsu-next-susfs", "", dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.Version != "v3.4.2-111-g4d58e755" {
		t.Fatalf("guessed version %q", a.Version)
	}
	if a.Match("ksuinit-*") == "" {
		t.Fatal("Match should find ksuinit")
	}

	armDir := t.TempDir()
	for _, n := range []string{"KernelSU_v3.3.2_32767-release.apk", "ksud-aarch64-apple-darwin"} {
		os.WriteFile(filepath.Join(armDir, n), []byte(n), 0o644)
	}
	arm, err := OpenFor("kernelsu", sdk.ArchARM64, "", armDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if arm.Version != "v3.3.2" || arm.Arch != sdk.ArchARM64 {
		t.Fatalf("arm local assets = %+v", arm)
	}

	armSusfsDir := t.TempDir()
	for _, n := range []string{
		"avd-targets-arm64.json",
		"susfs_guard_lkm_avd-aarch64-v3.4.2-112-gaabbccdd.zip",
	} {
		os.WriteFile(filepath.Join(armSusfsDir, n), []byte(n), 0o644)
	}
	armSusfs, err := OpenFor(SusfsVariant, sdk.ArchARM64, "", armSusfsDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if armSusfs.Version != "v3.4.2-112-gaabbccdd" || armSusfs.Arch != sdk.ArchARM64 {
		t.Fatalf("arm susfs local assets = %+v", armSusfs)
	}
}
