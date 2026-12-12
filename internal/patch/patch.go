// Package patch patches an AVD system image's ramdisk.img with the release's kernelsu.ko,
// using the release's host ksud (`ksud boot-patch`), and restores it.
package patch

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/leemikepop/avd-kernelsu-x86_64/internal/proc"
	"github.com/leemikepop/avd-kernelsu-x86_64/internal/release"
	"github.com/leemikepop/avd-kernelsu-x86_64/internal/sdk"
)

const (
	StockSuffix = ".stock"        // our backup of the untouched ramdisk
	StampName   = ".avd-ksu.json" // written next to ramdisk.img after an in-place patch
)

// Target is one supported AVD kernel from avd-targets*.json.
type Target struct {
	ID            string `json:"id"`
	Arch          string `json:"arch,omitempty"`
	Label         string `json:"label"`
	APILevel      string `json:"api_level"`
	KMI           string `json:"kmi"`
	BuildID       string `json:"build_id"`
	KernelRelease string `json:"kernel_release"`
}

// Targets is avd-targets.json or avd-targets-arm64.json.
type Targets struct {
	Targets []Target `json:"targets"`
}

// LoadTargets reads the release's targets catalog for as.Arch.
func LoadTargets(as *release.Assets) (*Targets, error) {
	return LoadTargetsFor(as, as.Arch)
}

// LoadTargetsFor reads the release's targets catalog for arch (avd-targets-arm64.json on arm64,
// falling back to arch-matching entries in avd-targets.json).
func LoadTargetsFor(as *release.Assets, arch string) (*Targets, error) {
	if arch == "" {
		arch = sdk.ArchX86_64
	}
	file := "avd-targets.json"
	if arch == sdk.ArchARM64 && as.Has("avd-targets-arm64.json") {
		file = "avd-targets-arm64.json"
	}
	p, err := as.Get(file)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var all Targets
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	var filtered Targets
	for _, t := range all.Targets {
		tArch := t.Arch
		if tArch == "" {
			if file == "avd-targets-arm64.json" {
				tArch = sdk.ArchARM64
			} else {
				tArch = sdk.ArchX86_64
			}
		}
		if tArch == arch {
			t.Arch = tArch
			filtered.Targets = append(filtered.Targets, t)
		}
	}
	return &filtered, nil
}

// Match returns the target built for this exact kernel release.
// Exact kernel release matches win over build_id fallback, and build_id fallback requires the
// same page-size suffix (-4k vs none) so 4 KB and 16 KB arm64 builds never cross-match.
func (ts *Targets) Match(rel string) (Target, error) {
	for _, t := range ts.Targets {
		if rel == t.KernelRelease {
			return t, nil
		}
	}
	is4k := strings.HasSuffix(rel, "-4k")
	for _, t := range ts.Targets {
		if t.BuildID == "" || strings.HasSuffix(t.KernelRelease, "-4k") != is4k {
			continue
		}
		if strings.HasSuffix(rel, "-ab"+t.BuildID) || strings.HasSuffix(rel, "-ab"+t.BuildID+"-4k") {
			return t, nil
		}
	}
	var known []string
	for _, t := range ts.Targets {
		known = append(known, fmt.Sprintf("%s: %s", t.ID, t.KernelRelease))
	}
	return Target{}, fmt.Errorf("no prebuilt LKM for kernel %s.\nSupported kernels:\n  %s\n"+
		"Update the system image in SDK Manager, or open an issue with this kernel string.",
		rel, strings.Join(known, "\n  "))
}

// ARM64LKM returns the ARM64 GKI kernelsu.ko asset name for kmi in as, or "".
func ARM64LKM(as *release.Assets, kmi string) string {
	for _, name := range []string{
		fmt.Sprintf("lkm-aarch64-%s_kernelsu.ko", kmi),
		fmt.Sprintf("aarch64_%s_kernelsu.ko", kmi),
		fmt.Sprintf("aarch64-%s_kernelsu.ko", kmi),
		fmt.Sprintf("%s_kernelsu.ko", kmi),
	} {
		if as.Has(name) {
			return name
		}
	}
	return ""
}

// ARM64KMIs returns the sorted GKI KMI names that have an ARM64 LKM in as.
func ARM64KMIs(as *release.Assets) []string {
	seen := map[string]bool{}
	for _, n := range as.Names() {
		if !strings.HasSuffix(n, "_kernelsu.ko") ||
			strings.HasPrefix(n, "lkm-x86_64-") ||
			strings.HasPrefix(n, "x86_64_") ||
			strings.HasPrefix(n, "x86_64-") {
			continue
		}
		kmi := strings.TrimSuffix(n, "_kernelsu.ko")
		for _, p := range []string{"lkm-aarch64-", "aarch64_", "aarch64-"} {
			if strings.HasPrefix(kmi, p) {
				kmi = strings.TrimPrefix(kmi, p)
				break
			}
		}
		if strings.HasPrefix(kmi, "android") {
			seen[kmi] = true
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ResolveTarget checks whether as supports this kernel (exact target catalog for x86_64 and
// arm64 kernelsu-next-susfs; KMI lookup against upstream ARM64 GKI LKMs for arm64 kernelsu /
// kernelsu-next).
func ResolveTarget(as *release.Assets, ki sdk.KernelInfo) (Target, error) {
	if ki.Arch == sdk.ArchARM64 && as.Variant != release.SusfsVariant {
		kmi, err := sdk.ParseKMI(ki.Release)
		if err != nil {
			return Target{}, err
		}
		if ARM64LKM(as, kmi) == "" {
			return Target{}, fmt.Errorf("no ARM64 LKM for KMI %s (%s) in %s %s (available KMIs: %s)",
				kmi, ki.Release, as.Variant, as.Version, strings.Join(ARM64KMIs(as), ", "))
		}
		return Target{ID: "arm64-" + kmi, Arch: sdk.ArchARM64, Label: "ARM64 GKI (" + kmi + ")", KMI: kmi, KernelRelease: ki.Release}, nil
	}
	ts, err := LoadTargetsFor(as, ki.Arch)
	if err != nil {
		return Target{}, err
	}
	return ts.Match(ki.Release)
}

// HostKsudName returns the host ksud asset name in as for the current OS/arch.
func HostKsudName(as *release.Assets) (string, error) {
	triple, ext := HostTriple()
	for _, name := range []string{
		fmt.Sprintf("ksud-%s-%s-%s%s", as.Variant, as.Version, triple, ext),
		fmt.Sprintf("ksud-%s%s", triple, ext),
	} {
		if as.Has(name) {
			return name, nil
		}
	}
	hint := ""
	if runtime.GOOS == "windows" && as.Arch == sdk.ArchARM64 && as.Variant == "kernelsu-next" {
		hint = " (upstream KernelSU-Next releases do not attach a Windows ksud.exe; use kernelsu or pass --ksud)"
	}
	return "", fmt.Errorf("no host ksud for %s in %s %s%s", triple, as.Variant, as.Version, hint)
}

// Stamp records an in-place patch.
type Stamp struct {
	Variant string `json:"variant"`
	Version string `json:"version"`
	Arch    string `json:"arch,omitempty"`
	Target  string `json:"target"`
	Kernel  string `json:"kernel"`
}

// RamdiskState describes the image's ramdisk.img for `list` and `status`.
func RamdiskState(img string) string {
	if b, err := os.ReadFile(filepath.Join(img, StampName)); err == nil {
		var s Stamp
		if json.Unmarshal(b, &s) == nil {
			return fmt.Sprintf("patched with %s %s (%s)", s.Variant, s.Version, s.Target)
		}
	}
	if exists(filepath.Join(img, "ramdisk.img"+StockSuffix)) {
		return "has avd-ksu backup but no stamp (unknown state)"
	}
	if exists(filepath.Join(img, "ramdisk.img.backup")) {
		return "probably patched by rootAVD/Magisk (ramdisk.img.backup present)"
	}
	if exists(filepath.Join(img, "ramdisk.img")) {
		return "stock"
	}
	return "missing ramdisk.img"
}

// InPlace reports whether the image's ramdisk.img is replaced by an avd-ksu patch.
func InPlace(img string) bool { return exists(filepath.Join(img, "ramdisk.img"+StockSuffix)) }

// stockSource picks the untouched ramdisk to patch from.
func stockSource(img string, log io.Writer) string {
	if p := filepath.Join(img, "ramdisk.img"+StockSuffix); exists(p) {
		return p
	}
	if p := filepath.Join(img, "ramdisk.img.backup"); exists(p) {
		fmt.Fprintln(log, "note: ramdisk.img.backup found (rootAVD/Magisk); using it as the stock ramdisk")
		return p
	}
	return filepath.Join(img, "ramdisk.img")
}

// HostTriple is the Rust target of the host ksud for this OS.
func HostTriple() (triple, ext string) {
	arch := "x86_64"
	if runtime.GOARCH == "arm64" {
		arch = "aarch64"
	}
	switch runtime.GOOS {
	case "windows":
		return "x86_64-pc-windows-gnu", ".exe"
	case "darwin":
		return arch + "-apple-darwin", ""
	}
	return arch + "-unknown-linux-musl", ""
}

// AndroidKsud is the release's 16 KB aligned on-device x86_64 ksud.
func AndroidKsud(variant, version string) string {
	return AndroidKsudFor(variant, sdk.ArchX86_64, version)
}

// AndroidKsudFor is the release's 16 KB aligned on-device ksud for arch.
func AndroidKsudFor(variant, arch, version string) string {
	if arch == "" {
		arch = sdk.ArchX86_64
	}
	return fmt.Sprintf("ksud-%s-%s-%s-linux-android", variant, version, arch)
}

// Options for Patch.
type Options struct {
	ImageDir   string
	Assets     *release.Assets
	Out        string // write the patched ramdisk here; "" replaces the SDK ramdisk.img
	AllowShell bool   // root for adb shell (ksud boot-patch --allow-shell)
	Force      bool   // patch even where root is known not to work
	KoPath     string // hidden --ko
	KsudPath   string // hidden --ksud
	Log        io.Writer
}

// Result of Patch.
type Result struct {
	Target  Target
	Arch    string
	Kernel  string
	Is16K   bool
	Written string // the patched ramdisk
	InPlace bool
}

// ErrNo16KKsud: a 16 KB image without a 16 KB aligned ksud in the release cannot get root.
var ErrNo16KKsud = errors.New("16 KB image without a 16 KB aligned ksud")

// Patch patches the image's stock ramdisk.
func Patch(o Options) (*Result, error) {
	log := o.Log
	if log == nil {
		log = io.Discard
	}
	as := o.Assets
	ki, err := sdk.InspectKernel(filepath.Join(o.ImageDir, "kernel-ranchu"))
	if err != nil {
		return nil, err
	}
	t, err := ResolveTarget(as, ki)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(log, "kernel %s (%s) -> target %s (KMI %s)\n", ki.Release, ki.Arch, t.ID, t.KMI)
	res := &Result{Target: t, Arch: ki.Arch, Kernel: ki.Release, Is16K: sdk.PageSize16K(o.ImageDir)}
	if strings.HasPrefix(as.Variant, "kernelsu-next") && res.Is16K &&
		!as.Has(AndroidKsudFor(as.Variant, ki.Arch, as.Version)) {
		msg := "this is a 16 KB image. The KernelSU-Next manager ships a ksud that is not 16 KB aligned, " +
			"and this release has no 16 KB aligned ksud to replace it, so root will not activate (KernelSU works)."
		if as.Variant == release.SusfsVariant && !o.Force {
			return nil, fmt.Errorf("%w: %s Pass --force to patch it anyway", ErrNo16KKsud, msg)
		}
		fmt.Fprintf(log, "warning: %s Continuing anyway.\n", msg)
	}

	v := as.Version
	ko := o.KoPath
	if ko == "" {
		var koName string
		if ki.Arch == sdk.ArchARM64 && as.Variant != release.SusfsVariant {
			koName = ARM64LKM(as, t.KMI)
		} else {
			koName = fmt.Sprintf("%s_%s-%s_kernelsu.ko", t.ID, as.Variant, v)
		}
		if ko, err = as.Get(koName); err != nil {
			return nil, err
		}
	}
	ksud := o.KsudPath
	if ksud == "" {
		ksudName, err := HostKsudName(as)
		if err != nil {
			return nil, err
		}
		if ksud, err = as.Get(ksudName); err != nil {
			return nil, err
		}
	}
	var ksuinit string
	if ki.Arch == sdk.ArchARM64 {
		// Release-built arm64 variants ship ksuinit-aarch64-<variant>-<version>; upstream
		// tiann/KernelSU ships ksuinit-aarch64; upstream KernelSU-Next embeds it inside ksud.
		for _, initName := range []string{
			fmt.Sprintf("ksuinit-aarch64-%s-%s", as.Variant, v),
			"ksuinit-aarch64",
		} {
			if as.Has(initName) {
				if ksuinit, err = as.Get(initName); err != nil {
					return nil, err
				}
				break
			}
		}
	} else {
		initName := fmt.Sprintf("ksuinit-x86_64-%s-%s", as.Variant, v)
		if !as.Has(initName) && as.Has("ksuinit-x86_64") {
			initName = "ksuinit-x86_64"
		}
		if ksuinit, err = as.Get(initName); err != nil {
			return nil, err
		}
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(ksud); err == nil {
			os.Chmod(ksud, st.Mode()|0o111)
		}
	}

	src := stockSource(o.ImageDir, log)
	tmp, err := os.MkdirTemp("", "avd-ksu-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	workIn := filepath.Join(tmp, "ramdisk.img")
	if err := copyFile(src, workIn); err != nil {
		return nil, err
	}
	args := []string{"boot-patch", "-b", workIn, "--ramdisk", "--arch", ki.Arch,
		"-m", ko, "--kmi", t.KMI, "-o", tmp, "--out-name", "patched.img"}
	if ksuinit != "" {
		args = append(args, "-i", ksuinit)
	}
	if o.AllowShell {
		args = append(args, "--allow-shell")
	}
	fmt.Fprintf(log, "$ %s %s\n", ksud, strings.Join(args, " "))
	cmd := exec.Command(ksud, args...)
	cmd.Stdout, cmd.Stderr = log, log
	proc.HideWindow(cmd)
	runErr := cmd.Run()
	out := filepath.Join(tmp, "patched.img")
	if runErr != nil || !exists(out) {
		return nil, errors.New("ksud boot-patch failed (a Magisk-patched ramdisk needs its original; see README)")
	}
	if o.Out != "" {
		if err := os.MkdirAll(filepath.Dir(o.Out), 0o755); err != nil {
			return nil, err
		}
		if err := copyFile(out, o.Out); err != nil {
			return nil, err
		}
		res.Written = o.Out
		return res, nil
	}
	backup := filepath.Join(o.ImageDir, "ramdisk.img"+StockSuffix)
	if !exists(backup) {
		if err := copyFile(src, backup); err != nil {
			return nil, err
		}
		fmt.Fprintf(log, "backup: %s\n", backup)
	}
	dst := filepath.Join(o.ImageDir, "ramdisk.img")
	if err := copyFile(out, dst); err != nil {
		return nil, err
	}
	stamp, _ := json.MarshalIndent(Stamp{Variant: as.Variant, Version: v, Arch: ki.Arch, Target: t.ID, Kernel: ki.Release}, "", "  ")
	if err := os.WriteFile(filepath.Join(o.ImageDir, StampName), stamp, 0o644); err != nil {
		return nil, err
	}
	res.Written, res.InPlace = dst, true
	return res, nil
}

// Restore puts the stock ramdisk back after an in-place patch.
func Restore(img string) error {
	backup := filepath.Join(img, "ramdisk.img"+StockSuffix)
	if !exists(backup) {
		return fmt.Errorf("no %s in %s; nothing to restore", filepath.Base(backup), img)
	}
	if err := copyFile(backup, filepath.Join(img, "ramdisk.img")); err != nil {
		return err
	}
	if err := os.Remove(backup); err != nil {
		return err
	}
	os.Remove(filepath.Join(img, StampName))
	return nil
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// copyFile copies src to dst, keeping the modification time like shutil.copy2.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	os.Chtimes(tmp, st.ModTime(), st.ModTime())
	return os.Rename(tmp, dst)
}
