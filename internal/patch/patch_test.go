package patch

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/leemikepop/avd-kernelsu-x86_64/internal/release"
	"github.com/leemikepop/avd-kernelsu-x86_64/internal/sdk"
)

func TestMatch(t *testing.T) {
	ts := &Targets{Targets: []Target{
		{ID: "a16-api36.0-6.6", BuildID: "13070261", KernelRelease: "6.6.66-android15-8-gb66429556fb8-ab13070261"},
		{ID: "a15-api35-6.6", BuildID: "12345", KernelRelease: "6.6.57-android15-8-gaaaa-ab12345"},
	}}
	if t1, err := ts.Match("6.6.66-android15-8-gb66429556fb8-ab13070261"); err != nil || t1.ID != "a16-api36.0-6.6" {
		t.Fatalf("exact: %v %v", t1, err)
	}
	// Same build id, local version suffix differs: still that build.
	if t1, err := ts.Match("6.6.57-android15-8-gbbbb-dirty-ab12345"); err != nil || t1.ID != "a15-api35-6.6" {
		t.Fatalf("build id: %v %v", t1, err)
	}
	if _, err := ts.Match("6.6.99-android15-ab1"); err == nil || !strings.Contains(err.Error(), "a15-api35-6.6: ") {
		t.Fatalf("unknown kernel error should list targets: %v", err)
	}

	// Shared build_id between 4 KB (-4k) and 16 KB (no suffix) arm64 kernels must not cross-match.
	armTS := &Targets{Targets: []Target{
		{ID: "arm64-a15-api35-6.6", Arch: sdk.ArchARM64, BuildID: "11987101", KernelRelease: "6.6.30-android15-8-gdd9c02ccfe27-ab11987101-4k"},
		{ID: "arm64-a15-api35-16k-6.6", Arch: sdk.ArchARM64, BuildID: "11987101", KernelRelease: "6.6.30-android15-8-gdd9c02ccfe27-ab11987101"},
	}}
	if got, err := armTS.Match("6.6.30-android15-8-gdd9c02ccfe27-ab11987101-4k"); err != nil || got.ID != "arm64-a15-api35-6.6" {
		t.Fatalf("arm64 4k exact: %+v %v", got, err)
	}
	if got, err := armTS.Match("6.6.30-android15-8-gdd9c02ccfe27-ab11987101"); err != nil || got.ID != "arm64-a15-api35-16k-6.6" {
		t.Fatalf("arm64 16k exact: %+v %v", got, err)
	}
	if got, err := armTS.Match("6.6.30-android15-8-gdifferent-ab11987101"); err != nil || got.ID != "arm64-a15-api35-16k-6.6" {
		t.Fatalf("arm64 16k build_id fallback: %+v %v", got, err)
	}
}

func TestRamdiskStateAndRestore(t *testing.T) {
	img := t.TempDir()
	if s := RamdiskState(img); s != "missing ramdisk.img" {
		t.Fatal(s)
	}
	os.WriteFile(filepath.Join(img, "ramdisk.img"), []byte("stock"), 0o644)
	if s := RamdiskState(img); s != "stock" {
		t.Fatal(s)
	}
	if err := Restore(img); err == nil {
		t.Fatal("restore without backup should fail")
	}
	os.WriteFile(filepath.Join(img, "ramdisk.img.backup"), []byte("stock"), 0o644)
	if s := RamdiskState(img); !strings.Contains(s, "rootAVD") {
		t.Fatal(s)
	}
	// What an in-place Patch leaves behind:
	os.WriteFile(filepath.Join(img, "ramdisk.img"+StockSuffix), []byte("stock"), 0o644)
	os.WriteFile(filepath.Join(img, "ramdisk.img"), []byte("patched"), 0o644)
	os.WriteFile(filepath.Join(img, StampName), []byte(`{"variant":"kernelsu","version":"v3.3.1","target":"t1","kernel":"k"}`), 0o644)
	if s := RamdiskState(img); s != "patched with kernelsu v3.3.1 (t1)" {
		t.Fatal(s)
	}
	if !InPlace(img) {
		t.Fatal("InPlace should be true")
	}
	if src := stockSource(img, os.Stderr); filepath.Base(src) != "ramdisk.img"+StockSuffix {
		t.Fatalf("stock source %s", src)
	}
	if err := Restore(img); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(img, "ramdisk.img"))
	if string(b) != "stock" || InPlace(img) {
		t.Fatalf("after restore: %q inplace=%v", b, InPlace(img))
	}
	if _, err := os.Stat(filepath.Join(img, StampName)); err == nil {
		t.Fatal("stamp should be removed")
	}
}

func makeARM64Kernel(t *testing.T, path, banner string) {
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

func TestARM64ResolveAndLKM(t *testing.T) {
	cases := []struct {
		name     string
		variant  string
		files    []string
		release  string
		wantLKM  string
		wantKMI  string
		wantErr  bool
	}{
		{
			name:    "upstream kernelsu",
			variant: "kernelsu",
			files:   []string{"KernelSU_v3.3.2_32767-release.apk", "lkm-aarch64-android15-6.6_kernelsu.ko", "lkm-x86_64-android15-6.6_kernelsu.ko"},
			release: "6.6.66-android15-8-gb66429556fb8-ab13070261-4k",
			wantLKM: "lkm-aarch64-android15-6.6_kernelsu.ko",
			wantKMI: "android15-6.6",
		},
		{
			name:    "upstream kernelsu-next underscore",
			variant: "kernelsu-next",
			files:   []string{"KernelSU_Next_v3.4.2_33355-release.apk", "aarch64_android16-6.12_kernelsu.ko", "x86_64_android16-6.12_kernelsu.ko"},
			release: "6.12.58-android16-6-gccafb60de224-ab14828483",
			wantLKM: "aarch64_android16-6.12_kernelsu.ko",
			wantKMI: "android16-6.12",
		},
		{
			name:    "upstream kernelsu-next hyphen",
			variant: "kernelsu-next",
			files:   []string{"KernelSU_Next_v3.4.0_33294-release.apk", "aarch64-android15-6.6_kernelsu.ko"},
			release: "6.6.30-android15-8-gdd9c02ccfe27-ab11987101-4k",
			wantLKM: "aarch64-android15-6.6_kernelsu.ko",
			wantKMI: "android15-6.6",
		},
		{
			name:    "missing KMI",
			variant: "kernelsu",
			files:   []string{"KernelSU_v3.3.2_32767-release.apk", "lkm-aarch64-android15-6.6_kernelsu.ko"},
			release: "6.12.58-android16-6-gccafb60de224-ab14828483",
			wantErr: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range c.files {
				os.WriteFile(filepath.Join(dir, f), []byte(f), 0o644)
			}
			as, err := release.OpenFor(c.variant, sdk.ArchARM64, "", dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			tgt, err := ResolveTarget(as, sdk.KernelInfo{Arch: sdk.ArchARM64, Release: c.release})
			if c.wantErr {
				if err == nil || !strings.Contains(err.Error(), "android15-6.6") {
					t.Fatalf("want missing KMI error listing available KMIs, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tgt.KMI != c.wantKMI || ARM64LKM(as, tgt.KMI) != c.wantLKM {
				t.Fatalf("got tgt=%+v lkm=%q", tgt, ARM64LKM(as, tgt.KMI))
			}
		})
	}
}

func TestPatchARM64Invocation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake ksud")
	}
	triple, ext := HostTriple()
	for _, withKsuinit := range []bool{true, false} {
		name := "embedded_ksuinit"
		if withKsuinit {
			name = "external_ksuinit"
		}
		t.Run(name, func(t *testing.T) {
			imgDir := t.TempDir()
			makeARM64Kernel(t, filepath.Join(imgDir, "kernel-ranchu"),
				"Linux version 6.6.66-android15-8-gb66429556fb8-ab13070261-4k (kleaf@build-host)")
			os.WriteFile(filepath.Join(imgDir, "ramdisk.img"), []byte("stock-ramdisk"), 0o644)

			assetsDir := t.TempDir()
			argsLog := filepath.Join(t.TempDir(), "args.txt")
			ksudName := "ksud-" + triple + ext
			// Fake ksud records argv and creates the expected -o <tmp>/patched.img output.
			script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + argsLog + "\"\n" +
				"out=\"\"\nwhile [ $# -gt 0 ]; do\n  case \"$1\" in\n    -o) out=\"$2\"; shift ;;\n  esac\n  shift\ndone\n" +
				"printf 'patched-arm64' > \"$out/patched.img\"\n"
			os.WriteFile(filepath.Join(assetsDir, ksudName), []byte(script), 0o755)
			os.WriteFile(filepath.Join(assetsDir, "KernelSU_v3.3.2_32767-release.apk"), []byte("apk"), 0o644)
			os.WriteFile(filepath.Join(assetsDir, "lkm-aarch64-android15-6.6_kernelsu.ko"), []byte("ko"), 0o644)
			if withKsuinit {
				os.WriteFile(filepath.Join(assetsDir, "ksuinit-aarch64"), []byte("init"), 0o644)
			}

			as, err := release.OpenFor("kernelsu", sdk.ArchARM64, "", assetsDir, nil)
			if err != nil {
				t.Fatal(err)
			}
			outImg := filepath.Join(t.TempDir(), "out.img")
			res, err := Patch(Options{ImageDir: imgDir, Assets: as, Out: outImg})
			if err != nil {
				t.Fatal(err)
			}
			if res.Arch != sdk.ArchARM64 || res.Target.KMI != "android15-6.6" || res.Written != outImg {
				t.Fatalf("unexpected result: %+v", res)
			}
			gotArgs, err := os.ReadFile(argsLog)
			if err != nil {
				t.Fatal(err)
			}
			argsStr := string(gotArgs)
			if !strings.Contains(argsStr, "--arch\naarch64\n") || !strings.Contains(argsStr, "--kmi\nandroid15-6.6\n") {
				t.Fatalf("unexpected ksud args:\n%s", argsStr)
			}
			hasInit := strings.Contains(argsStr, "\n-i\n")
			if hasInit != withKsuinit {
				t.Fatalf("hasInit=%v want %v; args:\n%s", hasInit, withKsuinit, argsStr)
			}
		})
	}
}

func TestPatchARM64SusfsInvocation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake ksud")
	}
	triple, ext := HostTriple()
	ver := "v3.4.2-112-gaabbccdd"
	rel := "6.6.66-android15-8-gd0c43a640eab-ab13812146"

	imgDir := t.TempDir()
	makeARM64Kernel(t, filepath.Join(imgDir, "kernel-ranchu"), "Linux version "+rel+" (kleaf@build-host)")
	os.WriteFile(filepath.Join(imgDir, "ramdisk.img"), []byte("stock-ramdisk"), 0o644)
	os.WriteFile(filepath.Join(imgDir, "source.properties"), []byte("SystemImage.TagId=google_apis_playstore_ps16k\n"), 0o644)

	assetsDir := t.TempDir()
	argsLog := filepath.Join(t.TempDir(), "args.txt")
	ksudName := "ksud-" + release.SusfsVariant + "-" + ver + "-" + triple + ext
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + argsLog + "\"\n" +
		"out=\"\"\nwhile [ $# -gt 0 ]; do\n  case \"$1\" in\n    -o) out=\"$2\"; shift ;;\n  esac\n  shift\ndone\n" +
		"printf 'patched-arm64-susfs' > \"$out/patched.img\"\n"
	os.WriteFile(filepath.Join(assetsDir, ksudName), []byte(script), 0o755)
	os.WriteFile(filepath.Join(assetsDir, "avd-targets-arm64.json"), []byte(`{
		"targets": [{
			"id": "arm64-a16-api36.0-16k-6.6",
			"arch": "aarch64",
			"kmi": "android15-6.6",
			"build_id": "13812146",
			"kernel_release": "`+rel+`"
		}]
	}`), 0o644)
	os.WriteFile(filepath.Join(assetsDir, "arm64-a16-api36.0-16k-6.6_"+release.SusfsVariant+"-"+ver+"_kernelsu.ko"), []byte("ko"), 0o644)
	os.WriteFile(filepath.Join(assetsDir, "ksuinit-aarch64-"+release.SusfsVariant+"-"+ver), []byte("init"), 0o644)
	os.WriteFile(filepath.Join(assetsDir, AndroidKsudFor(release.SusfsVariant, sdk.ArchARM64, ver)), []byte("ksud16k"), 0o644)

	as, err := release.OpenFor(release.SusfsVariant, sdk.ArchARM64, ver, assetsDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	outImg := filepath.Join(t.TempDir(), "out.img")
	res, err := Patch(Options{ImageDir: imgDir, Assets: as, Out: outImg, AllowShell: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Arch != sdk.ArchARM64 || !res.Is16K || res.Target.ID != "arm64-a16-api36.0-16k-6.6" {
		t.Fatalf("unexpected arm64 susfs result: %+v", res)
	}
	gotArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	argsStr := string(gotArgs)
	for _, want := range []string{"--arch\naarch64\n", "--kmi\nandroid15-6.6\n", "ksuinit-aarch64-" + release.SusfsVariant + "-" + ver, "--allow-shell"} {
		if !strings.Contains(argsStr, want) {
			t.Fatalf("missing %q in ksud args:\n%s", want, argsStr)
		}
	}
}
