// Package sdk finds the Android SDK, the AVDs and their system images, and inspects x86_64 and
// arm64 kernel-ranchu binaries.
package sdk

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Kernel architectures (matching ksud's --arch values).
const (
	ArchX86_64 = "x86_64"
	ArchARM64  = "aarch64"
)

// KernelInfo is the architecture and release string read from kernel-ranchu.
type KernelInfo struct {
	Arch    string // ArchX86_64 or ArchARM64
	Release string // e.g. "6.6.66-android15-8-gb66429556fb8-ab13070261-4k"
}

// Root returns the Android SDK directory: $ANDROID_SDK_ROOT, $ANDROID_HOME, or the default
// install location of Android Studio.
func Root() (string, error) {
	for _, k := range []string{"ANDROID_SDK_ROOT", "ANDROID_HOME"} {
		if v := os.Getenv(k); v != "" && isDir(v) {
			return v, nil
		}
	}
	home, _ := os.UserHomeDir()
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		local = home
	}
	for _, p := range []string{
		filepath.Join(local, "Android", "Sdk"),
		filepath.Join(home, "Library", "Android", "sdk"),
		filepath.Join(home, "Android", "Sdk"),
	} {
		if isDir(p) {
			return p, nil
		}
	}
	return "", errors.New("Android SDK not found; set ANDROID_SDK_ROOT")
}

// AVDHome returns the directory that holds <name>.ini and <name>.avd/.
func AVDHome() string {
	if v := os.Getenv("ANDROID_AVD_HOME"); v != "" {
		return v
	}
	base := os.Getenv("ANDROID_USER_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".android")
	}
	return filepath.Join(base, "avd")
}

// ReadINI parses key=value lines; other lines are ignored.
func ReadINI(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out, sc.Err()
}

// AVD is one Android Virtual Device.
type AVD struct {
	Name   string
	Dir    string            // <name>.avd
	Config map[string]string // its config.ini
}

// ListAVDs returns the AVDs in AVDHome, sorted by name.
func ListAVDs() ([]AVD, error) {
	home := AVDHome()
	inis, err := filepath.Glob(filepath.Join(home, "*.ini"))
	if err != nil {
		return nil, err
	}
	sort.Slice(inis, func(i, j int) bool { return strings.ToLower(inis[i]) < strings.ToLower(inis[j]) })
	var avds []AVD
	for _, ini := range inis {
		name := strings.TrimSuffix(filepath.Base(ini), ".ini")
		dir := filepath.Join(home, name+".avd")
		if meta, err := ReadINI(ini); err == nil && meta["path"] != "" && isDir(meta["path"]) {
			dir = meta["path"]
		}
		cfg, err := ReadINI(filepath.Join(dir, "config.ini"))
		if err != nil {
			continue
		}
		avds = append(avds, AVD{Name: name, Dir: dir, Config: cfg})
	}
	return avds, nil
}

// FindAVD returns the AVD with this name.
func FindAVD(name string) (AVD, error) {
	avds, err := ListAVDs()
	if err != nil {
		return AVD{}, err
	}
	var known []string
	for _, a := range avds {
		if a.Name == name {
			return a, nil
		}
		known = append(known, a.Name)
	}
	return AVD{}, fmt.Errorf("AVD %q not found in %s; known: %s", name, AVDHome(), strings.Join(known, ", "))
}

// ImageDir returns the AVD's system image directory (image.sysdir.1 under the SDK).
func (a AVD) ImageDir() (string, error) {
	sysdir := strings.Trim(strings.ReplaceAll(a.Config["image.sysdir.1"], `\`, "/"), "/")
	if sysdir == "" {
		return "", errors.New("AVD config has no image.sysdir.1")
	}
	root, err := Root()
	if err != nil {
		return "", err
	}
	p := filepath.Join(root, filepath.FromSlash(sysdir))
	if _, err := os.Stat(filepath.Join(p, "kernel-ranchu")); err != nil {
		return "", fmt.Errorf("%s has no kernel-ranchu", p)
	}
	return p, nil
}

// InspectKernel reads the architecture and release string ("6.6.66-android15-8-...") from an
// x86_64 bzImage or an arm64 Linux Image (raw or gzip-compressed).
func InspectKernel(path string) (KernelInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return KernelInfo{}, err
	}
	defer f.Close()
	d := make([]byte, 0x10000)
	n, err := io.ReadFull(f, d)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return KernelInfo{}, err
	}
	d = d[:n]
	if len(d) >= 0x210 && string(d[0x202:0x206]) == "HdrS" {
		off := int(binary.LittleEndian.Uint16(d[0x20E:])) + 0x200
		if off >= len(d) {
			return KernelInfo{}, fmt.Errorf("%s: kernel version string out of range", path)
		}
		end := bytes.IndexByte(d[off:], 0)
		if end < 0 {
			return KernelInfo{}, fmt.Errorf("%s: unterminated kernel version string", path)
		}
		rel, _, _ := strings.Cut(string(d[off:off+end]), " ")
		return KernelInfo{Arch: ArchX86_64, Release: rel}, nil
	}

	var r io.Reader = io.MultiReader(bytes.NewReader(d), f)
	if len(d) >= 2 && d[0] == 0x1f && d[1] == 0x8b {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return KernelInfo{}, fmt.Errorf("%s: gzip header: %w", path, err)
		}
		defer gz.Close()
		r = gz
	}
	hdr := make([]byte, 64)
	hn, err := io.ReadFull(r, hdr)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return KernelInfo{}, err
	}
	hdr = hdr[:hn]
	if len(hdr) < 60 || string(hdr[56:60]) != "ARM\x64" {
		return KernelInfo{}, fmt.Errorf("%s is not an x86_64 bzImage or arm64 kernel Image", path)
	}
	rel, err := scanLinuxBanner(io.MultiReader(bytes.NewReader(hdr), r))
	if err != nil {
		return KernelInfo{}, fmt.Errorf("%s: %w", path, err)
	}
	return KernelInfo{Arch: ArchARM64, Release: rel}, nil
}

// KernelRelease reads the release string ("6.6.66-android15-8-...") from kernel-ranchu.
func KernelRelease(path string) (string, error) {
	ki, err := InspectKernel(path)
	return ki.Release, err
}

var bannerPrefix = []byte("Linux version ")

// scanLinuxBanner streams r in fixed-size chunks looking for "Linux version <digit>...".
func scanLinuxBanner(r io.Reader) (string, error) {
	const chunkSize = 64 * 1024
	const maxBanner = 256
	buf := make([]byte, chunkSize+maxBanner)
	carry := 0
	for {
		n, err := r.Read(buf[carry : carry+chunkSize])
		data := buf[:carry+n]
		eof := errors.Is(err, io.EOF)
		if rel, ok := findBannerRelease(data, eof); ok {
			return rel, nil
		}
		if eof {
			return "", errors.New("Linux version banner not found in arm64 kernel Image")
		}
		if err != nil {
			return "", err
		}
		if len(data) > maxBanner {
			copy(buf[:maxBanner], data[len(data)-maxBanner:])
			carry = maxBanner
		} else {
			carry = len(data)
		}
	}
}

func findBannerRelease(data []byte, eof bool) (string, bool) {
	for pos := 0; pos < len(data); {
		i := bytes.Index(data[pos:], bannerPrefix)
		if i < 0 {
			return "", false
		}
		start := pos + i + len(bannerPrefix)
		if start >= len(data) {
			return "", false
		}
		// Skip format strings such as "Linux version %s".
		if data[start] < '0' || data[start] > '9' {
			pos = start
			continue
		}
		end := start
		for end < len(data) && data[end] != ' ' && data[end] != '\n' && data[end] != 0 {
			end++
		}
		if end == len(data) && !eof {
			// Release token may be split across the chunk boundary; wait for the next chunk.
			return "", false
		}
		if end > start && bytes.ContainsRune(data[start:end], '.') {
			return string(data[start:end]), true
		}
		pos = start
	}
	return "", false
}

var kmiRe = regexp.MustCompile(`^(\d+\.\d+)[^\s]*-(android\d+)(?:-|$)`)

// ParseKMI extracts the GKI KMI ("android15-6.6") from a kernel release string.
func ParseKMI(release string) (string, error) {
	m := kmiRe.FindStringSubmatch(release)
	if m == nil {
		return "", fmt.Errorf("cannot determine GKI KMI from kernel release %q", release)
	}
	return m[2] + "-" + m[1], nil
}

// PageSize16K reports whether the image boots with 16 KB pages (page_shift=14 on x86_64, or
// page_size_16kb / _ps16k on arm64 and x86_64 SDK images).
func PageSize16K(imageDir string) bool {
	if b, err := os.ReadFile(filepath.Join(imageDir, "kernel_cmdline.txt")); err == nil && bytes.Contains(b, []byte("page_shift=14")) {
		return true
	}
	if b, err := os.ReadFile(filepath.Join(imageDir, "source.properties")); err == nil &&
		(bytes.Contains(b, []byte("page_size_16kb")) || bytes.Contains(b, []byte("_ps16k"))) {
		return true
	}
	slashed := filepath.ToSlash(imageDir)
	return strings.Contains(slashed, "_ps16k/") || strings.HasSuffix(slashed, "_ps16k")
}

// Exe returns the path of an SDK tool such as platform-tools/adb or emulator/emulator, adding
// .exe on Windows.
func Exe(parts ...string) (string, error) {
	root, err := Root()
	if err != nil {
		return "", err
	}
	p := filepath.Join(append([]string{root}, parts...)...) + exeSuffix
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("%s not found (install it in the SDK Manager)", p)
	}
	return p, nil
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
