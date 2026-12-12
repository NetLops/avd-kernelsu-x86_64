package sdk

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeBzImage writes a minimal bzImage header whose version string is ver.
func writeBzImage(t *testing.T, path, ver string) {
	t.Helper()
	d := make([]byte, 0x1000)
	copy(d[0x202:], "HdrS")
	const off = 0x400
	binary.LittleEndian.PutUint16(d[0x20E:], off-0x200)
	copy(d[off:], ver+"\x00")
	if err := os.WriteFile(path, d, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeARM64Image writes a minimal ARM64 kernel Image (optionally gzipped) whose banner crosses
// the 64 KiB chunk boundary when crossBoundary is true.
func writeARM64Image(t *testing.T, path, banner string, gz, crossBoundary bool) {
	t.Helper()
	size := 0x2000
	off := 0x400
	if crossBoundary {
		size = 64*1024 + 0x1000
		off = 64*1024 - 10
	}
	d := make([]byte, size)
	copy(d[56:60], "ARM\x64")
	// Format-string decoy that must be skipped before the real version banner.
	copy(d[0x100:], "Linux version %s (%s)\x00")
	copy(d[off:], banner+"\x00")
	if gz {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		if _, err := w.Write(d); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		d = buf.Bytes()
	}
	if err := os.WriteFile(path, d, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestKernelRelease(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "kernel-ranchu")
	writeBzImage(t, p, "6.6.66-android15-8-gb66429556fb8-ab13070261 (build@host) #1 SMP")
	ki, err := InspectKernel(p)
	if err != nil {
		t.Fatal(err)
	}
	if ki.Arch != ArchX86_64 || ki.Release != "6.6.66-android15-8-gb66429556fb8-ab13070261" {
		t.Fatalf("got %+v", ki)
	}

	// Raw ARM64 Image (with decoy format string and banner crossing 64 KiB chunk boundary).
	rawArm := filepath.Join(dir, "Image")
	writeARM64Image(t, rawArm, "Linux version 6.6.30-android15-8-gdd9c02ccfe27-ab11987101-4k (kleaf@build-host)", false, true)
	ki, err = InspectKernel(rawArm)
	if err != nil {
		t.Fatal(err)
	}
	if ki.Arch != ArchARM64 || ki.Release != "6.6.30-android15-8-gdd9c02ccfe27-ab11987101-4k" {
		t.Fatalf("raw arm64 got %+v", ki)
	}

	// Gzipped ARM64 Image (standard Android Studio arm64-v8a kernel-ranchu).
	gzArm := filepath.Join(dir, "Image.gz")
	writeARM64Image(t, gzArm, "Linux version 6.12.58-android16-6-gccafb60de224-ab14828483 (kleaf@build-host)", true, false)
	ki, err = InspectKernel(gzArm)
	if err != nil {
		t.Fatal(err)
	}
	if ki.Arch != ArchARM64 || ki.Release != "6.12.58-android16-6-gccafb60de224-ab14828483" {
		t.Fatalf("gz arm64 got %+v", ki)
	}

	// Unrecognized binary.
	bad := filepath.Join(dir, "junk")
	os.WriteFile(bad, make([]byte, 0x1000), 0o644)
	if _, err := InspectKernel(bad); err == nil || !strings.Contains(err.Error(), "arm64") {
		t.Fatalf("want unrecognized kernel error, got %v", err)
	}
}

func TestParseKMI(t *testing.T) {
	cases := map[string]string{
		"5.10.168-android12-9-g1234":                      "android12-5.10",
		"5.15.119-android13-8-gabc-ab10871489":            "android13-5.15",
		"6.1.23-android14-4-00257-g7e35-ab9964412":        "android14-6.1",
		"6.6.30-android15-8-gdd9c02ccfe27-ab11987101-4k":  "android15-6.6",
		"6.12.58-android16-6-gccafb60de224-ab14828483":    "android16-6.12",
		"6.18.0-android17-1-gdeadbeef":                    "android17-6.18",
	}
	for rel, want := range cases {
		got, err := ParseKMI(rel)
		if err != nil || got != want {
			t.Errorf("ParseKMI(%q) = %q, %v; want %q", rel, got, err, want)
		}
	}
	if _, err := ParseKMI("6.6.57-custom"); err == nil {
		t.Fatal("non-GKI release should fail")
	}
}

func TestReadINI(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.ini")
	os.WriteFile(p, []byte("abi.type = x86_64\r\nimage.sysdir.1=system-images\\android-35\\google_apis_playstore\\x86_64\\\nnoise\nk=a=b\n"), 0o644)
	m, err := ReadINI(p)
	if err != nil {
		t.Fatal(err)
	}
	if m["abi.type"] != "x86_64" || m["k"] != "a=b" || !strings.HasPrefix(m["image.sysdir.1"], "system-images\\") {
		t.Fatalf("got %v", m)
	}
}

func TestListAVDsAndImageDir(t *testing.T) {
	root := t.TempDir()
	sdkDir := filepath.Join(root, "sdk")
	img := filepath.Join(sdkDir, "system-images", "android-35", "google_apis_playstore", "x86_64")
	os.MkdirAll(img, 0o755)
	writeBzImage(t, filepath.Join(img, "kernel-ranchu"), "6.6.57 x")
	home := filepath.Join(root, "avd")
	for _, n := range []string{"b-avd", "A-avd"} {
		os.MkdirAll(filepath.Join(home, n+".avd"), 0o755)
		os.WriteFile(filepath.Join(home, n+".ini"), []byte("path=/does/not/exist\n"), 0o644)
		os.WriteFile(filepath.Join(home, n+".avd", "config.ini"),
			[]byte("image.sysdir.1=system-images\\android-35\\google_apis_playstore\\x86_64\\\n"), 0o644)
	}
	os.WriteFile(filepath.Join(home, "orphan.ini"), []byte("path=/nope\n"), 0o644)
	t.Setenv("ANDROID_AVD_HOME", home)
	t.Setenv("ANDROID_SDK_ROOT", sdkDir)
	avds, err := ListAVDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(avds) != 2 || avds[0].Name != "A-avd" || avds[1].Name != "b-avd" {
		t.Fatalf("got %+v", avds)
	}
	got, err := avds[0].ImageDir()
	if err != nil || got != img {
		t.Fatalf("ImageDir = %q, %v", got, err)
	}
	if _, err := FindAVD("nope"); err == nil || !strings.Contains(err.Error(), "A-avd, b-avd") {
		t.Fatalf("FindAVD error = %v", err)
	}
}

func TestPageSize16K(t *testing.T) {
	dir := t.TempDir()
	if PageSize16K(dir) {
		t.Fatal("no cmdline file should mean 4 KB")
	}
	os.WriteFile(filepath.Join(dir, "kernel_cmdline.txt"), []byte("console=ttyS0 page_shift=14\n"), 0o644)
	if !PageSize16K(dir) {
		t.Fatal("page_shift=14 should mean 16 KB")
	}
	arm16k := t.TempDir()
	os.WriteFile(filepath.Join(arm16k, "source.properties"),
		[]byte("SystemImage.TagId=google_apis_playstore,page_size_16kb\n"), 0o644)
	if !PageSize16K(arm16k) {
		t.Fatal("page_size_16kb in source.properties should mean 16 KB")
	}
	ps16kDir := filepath.Join(t.TempDir(), "google_apis_playstore_ps16k", "arm64-v8a")
	os.MkdirAll(ps16kDir, 0o755)
	if !PageSize16K(ps16kDir) {
		t.Fatal("_ps16k path should mean 16 KB")
	}
}
