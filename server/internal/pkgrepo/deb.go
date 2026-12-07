package pkgrepo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
)

// PackageFile describes one file, symlink, or directory included in a .deb or .rpm package.
type PackageFile struct {
	// Path is an absolute Unix path inside the installed root (e.g., "/usr/bin/23step").
	Path string
	// Mode is the Unix permission bits (e.g., 0755, 0644). For directories, IsDir must be true.
	Mode int64
	// Body holds regular file contents (ignored for directories and symlinks).
	Body []byte
	// LinkTarget holds the symlink target when non-empty.
	LinkTarget string
	// IsDir marks a directory entry.
	IsDir bool
}

// DebSpec defines metadata and contents for building one .deb package.
type DebSpec struct {
	Name        string
	Version     string
	Arch        string // "amd64" or "arm64"
	Maintainer  string
	Homepage    string
	Section     string
	Priority    string
	Depends     []string
	Summary     string
	Description []string
	Files       []PackageFile
	BuildTime   time.Time
}

// DebBuilt holds the written .deb package metadata needed to index an APT repository.
type DebBuilt struct {
	Spec          DebSpec
	PoolRelPath   string // relative to APT root, e.g. "pool/main/2/23step/23step_0.2.0_amd64.deb"
	InstalledSize int64  // KiB
	Size          int64
	MD5           string
	SHA1          string
	SHA256        string
	SHA512        string
	RawBytes      []byte
}

// BuildDeb constructs a valid Debian binary package (.deb) in pure Go.
func BuildDeb(spec DebSpec) (*DebBuilt, error) {
	if spec.Name == "" || spec.Version == "" || spec.Arch == "" {
		return nil, fmt.Errorf("invalid deb spec: name, version, and arch are required")
	}
	if spec.Maintainer == "" {
		spec.Maintainer = "23step <konradjanica@23step.com>"
	}
	if spec.Homepage == "" {
		spec.Homepage = "https://23step.com"
	}
	if spec.Section == "" {
		spec.Section = "devel"
	}
	if spec.Priority == "" {
		spec.Priority = "optional"
	}
	mtime := spec.BuildTime.UTC()
	if mtime.IsZero() {
		mtime = time.Now().UTC()
	}

	// Build data.tar.gz and collect md5sums + installed size.
	var (
		dataBuf       bytes.Buffer
		md5Lines      []string
		installedByte int64
	)
	dataGz, err := gzip.NewWriterLevel(&dataBuf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	dataTar := tar.NewWriter(dataGz)

	// Collect all implicit parent directories so dpkg extracts cleanly.
	dirSet := map[string]bool{".": true}
	sortedFiles := make([]PackageFile, len(spec.Files))
	copy(sortedFiles, spec.Files)
	sort.Slice(sortedFiles, func(i, j int) bool {
		return sortedFiles[i].Path < sortedFiles[j].Path
	})

	for _, f := range sortedFiles {
		clean := strings.TrimPrefix(path.Clean("/"+f.Path), "/")
		if clean == "" {
			continue
		}
		if f.IsDir {
			addParentDirs(dirSet, clean)
			dirSet["./"+clean] = true
		} else {
			addParentDirs(dirSet, path.Dir(clean))
		}
	}

	dirs := make([]string, 0, len(dirSet))
	for d := range dirSet {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		name := d
		if !strings.HasSuffix(name, "/") {
			name += "/"
		}
		if err := dataTar.WriteHeader(&tar.Header{
			Name:     name,
			Typeflag: tar.TypeDir,
			Mode:     0o755,
			Uid:      0,
			Gid:      0,
			Uname:    "root",
			Gname:    "root",
			ModTime:  mtime,
			Format:   tar.FormatGNU,
		}); err != nil {
			return nil, fmt.Errorf("write deb dir %s: %w", name, err)
		}
	}

	for _, f := range sortedFiles {
		if f.IsDir {
			continue
		}
		clean := strings.TrimPrefix(path.Clean("/"+f.Path), "/")
		if clean == "" {
			continue
		}
		tarName := "./" + clean
		if f.LinkTarget != "" {
			if err := dataTar.WriteHeader(&tar.Header{
				Name:     tarName,
				Typeflag: tar.TypeSymlink,
				Linkname: f.LinkTarget,
				Mode:     0o777,
				Uid:      0,
				Gid:      0,
				Uname:    "root",
				Gname:    "root",
				ModTime:  mtime,
				Format:   tar.FormatGNU,
			}); err != nil {
				return nil, fmt.Errorf("write deb symlink %s: %w", tarName, err)
			}
			continue
		}
		mode := f.Mode
		if mode == 0 {
			mode = 0o644
		}
		if err := dataTar.WriteHeader(&tar.Header{
			Name:     tarName,
			Typeflag: tar.TypeReg,
			Mode:     mode,
			Size:     int64(len(f.Body)),
			Uid:      0,
			Gid:      0,
			Uname:    "root",
			Gname:    "root",
			ModTime:  mtime,
			Format:   tar.FormatGNU,
		}); err != nil {
			return nil, fmt.Errorf("write deb file header %s: %w", tarName, err)
		}
		if _, err := dataTar.Write(f.Body); err != nil {
			return nil, fmt.Errorf("write deb file body %s: %w", tarName, err)
		}
		sum := md5.Sum(f.Body)
		md5Lines = append(md5Lines, fmt.Sprintf("%s  %s", hex.EncodeToString(sum[:]), clean))
		installedByte += int64(len(f.Body))
	}

	if err := dataTar.Close(); err != nil {
		return nil, err
	}
	if err := dataGz.Close(); err != nil {
		return nil, err
	}

	installedKiB := (installedByte + 1023) / 1024
	if installedKiB < 1 {
		installedKiB = 1
	}

	// Build control stanza.
	controlText := renderDebControl(spec, installedKiB)
	sort.Strings(md5Lines)
	md5SumsText := strings.Join(md5Lines, "\n")
	if md5SumsText != "" {
		md5SumsText += "\n"
	}

	// Build control.tar.gz.
	var ctrlBuf bytes.Buffer
	ctrlGz, err := gzip.NewWriterLevel(&ctrlBuf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	ctrlTar := tar.NewWriter(ctrlGz)
	if err := ctrlTar.WriteHeader(&tar.Header{
		Name:     "./",
		Typeflag: tar.TypeDir,
		Mode:     0o755,
		Uid:      0,
		Gid:      0,
		Uname:    "root",
		Gname:    "root",
		ModTime:  mtime,
		Format:   tar.FormatGNU,
	}); err != nil {
		return nil, err
	}
	for _, entry := range []struct {
		name string
		body []byte
	}{
		{"./control", []byte(controlText)},
		{"./md5sums", []byte(md5SumsText)},
	} {
		if err := ctrlTar.WriteHeader(&tar.Header{
			Name:     entry.name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(entry.body)),
			Uid:      0,
			Gid:      0,
			Uname:    "root",
			Gname:    "root",
			ModTime:  mtime,
			Format:   tar.FormatGNU,
		}); err != nil {
			return nil, err
		}
		if _, err := ctrlTar.Write(entry.body); err != nil {
			return nil, err
		}
	}
	if err := ctrlTar.Close(); err != nil {
		return nil, err
	}
	if err := ctrlGz.Close(); err != nil {
		return nil, err
	}

	// Assemble ar archive.
	var arBuf bytes.Buffer
	arBuf.WriteString("!<arch>\n")
	if err := writeArMember(&arBuf, "debian-binary", []byte("2.0\n"), mtime); err != nil {
		return nil, err
	}
	if err := writeArMember(&arBuf, "control.tar.gz", ctrlBuf.Bytes(), mtime); err != nil {
		return nil, err
	}
	if err := writeArMember(&arBuf, "data.tar.gz", dataBuf.Bytes(), mtime); err != nil {
		return nil, err
	}

	raw := arBuf.Bytes()
	md5Hex, sha1Hex, sha256Hex, sha512Hex := hashBytesAll(raw)
	firstLetter := strings.ToLower(spec.Name[:1])
	fileName := fmt.Sprintf("%s_%s_%s.deb", spec.Name, spec.Version, spec.Arch)
	poolRel := path.Join("pool", "main", firstLetter, spec.Name, fileName)

	return &DebBuilt{
		Spec:          spec,
		PoolRelPath:   poolRel,
		InstalledSize: installedKiB,
		Size:          int64(len(raw)),
		MD5:           md5Hex,
		SHA1:          sha1Hex,
		SHA256:        sha256Hex,
		SHA512:        sha512Hex,
		RawBytes:      raw,
	}, nil
}

func addParentDirs(dirSet map[string]bool, relDir string) {
	if relDir == "" || relDir == "." || relDir == "/" {
		return
	}
	parts := strings.Split(relDir, "/")
	cur := "."
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		cur = cur + "/" + p
		dirSet[cur] = true
	}
}

func renderDebControl(spec DebSpec, installedKiB int64) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Package: %s\n", spec.Name)
	fmt.Fprintf(&b, "Version: %s\n", spec.Version)
	fmt.Fprintf(&b, "Architecture: %s\n", spec.Arch)
	fmt.Fprintf(&b, "Maintainer: %s\n", spec.Maintainer)
	fmt.Fprintf(&b, "Installed-Size: %d\n", installedKiB)
	if len(spec.Depends) > 0 {
		fmt.Fprintf(&b, "Depends: %s\n", strings.Join(spec.Depends, ", "))
	}
	fmt.Fprintf(&b, "Section: %s\n", spec.Section)
	fmt.Fprintf(&b, "Priority: %s\n", spec.Priority)
	fmt.Fprintf(&b, "Homepage: %s\n", spec.Homepage)
	fmt.Fprintf(&b, "Description: %s\n", spec.Summary)
	for _, line := range spec.Description {
		if strings.TrimSpace(line) == "" {
			b.WriteString(" .\n")
		} else {
			fmt.Fprintf(&b, " %s\n", line)
		}
	}
	return b.String()
}

func writeArMember(w io.Writer, name string, data []byte, mtime time.Time) error {
	header := fmt.Sprintf("%-16s%-12d%-6d%-6d%-8o%-10d`\n",
		name,
		mtime.Unix(),
		0,
		0,
		0o100644,
		len(data),
	)
	if len(header) != 60 {
		return fmt.Errorf("ar header for %q has invalid length %d", name, len(header))
	}
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	if len(data)%2 == 1 {
		if _, err := w.Write([]byte{'\n'}); err != nil {
			return err
		}
	}
	return nil
}

// WriteAPTRepo writes all .deb files, per-architecture Packages / Packages.gz
// indices, Release, and (when signer != nil) Release.gpg + clearsigned InRelease.
func WriteAPTRepo(aptRoot string, debs []*DebBuilt, signer *openpgp.Entity, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()

	byArch := map[string][]*DebBuilt{
		"amd64": {},
		"arm64": {},
	}
	for _, d := range debs {
		dest := filepath.Join(aptRoot, filepath.FromSlash(d.PoolRelPath))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dest, d.RawBytes, 0o644); err != nil {
			return err
		}
		byArch[d.Spec.Arch] = append(byArch[d.Spec.Arch], d)
	}

	arches := make([]string, 0, len(byArch))
	for a := range byArch {
		arches = append(arches, a)
	}
	sort.Strings(arches)

	type indexFile struct {
		relPath string // relative to dists/stable
		data    []byte
	}
	var releaseFiles []indexFile

	distDir := filepath.Join(aptRoot, "dists", "stable")
	for _, arch := range arches {
		pkgs := byArch[arch]
		sort.Slice(pkgs, func(i, j int) bool {
			if pkgs[i].Spec.Name != pkgs[j].Spec.Name {
				return pkgs[i].Spec.Name < pkgs[j].Spec.Name
			}
			return pkgs[i].Spec.Version < pkgs[j].Spec.Version
		})

		var pkgIndex bytes.Buffer
		for _, p := range pkgs {
			pkgIndex.WriteString(renderDebControl(p.Spec, p.InstalledSize))
			fmt.Fprintf(&pkgIndex, "Filename: %s\n", p.PoolRelPath)
			fmt.Fprintf(&pkgIndex, "Size: %d\n", p.Size)
			fmt.Fprintf(&pkgIndex, "MD5sum: %s\n", p.MD5)
			fmt.Fprintf(&pkgIndex, "SHA1: %s\n", p.SHA1)
			fmt.Fprintf(&pkgIndex, "SHA256: %s\n", p.SHA256)
			fmt.Fprintf(&pkgIndex, "SHA512: %s\n\n", p.SHA512)
		}
		rawIndex := pkgIndex.Bytes()

		var gzBuf bytes.Buffer
		gz, err := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression)
		if err != nil {
			return err
		}
		if _, err := gz.Write(rawIndex); err != nil {
			return err
		}
		if err := gz.Close(); err != nil {
			return err
		}

		binDir := filepath.Join(distDir, "main", "binary-"+arch)
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(binDir, "Packages"), rawIndex, 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(binDir, "Packages.gz"), gzBuf.Bytes(), 0o644); err != nil {
			return err
		}

		releaseFiles = append(releaseFiles,
			indexFile{relPath: path.Join("main", "binary-"+arch, "Packages"), data: rawIndex},
			indexFile{relPath: path.Join("main", "binary-"+arch, "Packages.gz"), data: gzBuf.Bytes()},
		)
	}

	sort.Slice(releaseFiles, func(i, j int) bool {
		return releaseFiles[i].relPath < releaseFiles[j].relPath
	})

	var rel bytes.Buffer
	fmt.Fprintf(&rel, "Origin: 23step\n")
	fmt.Fprintf(&rel, "Label: 23step\n")
	fmt.Fprintf(&rel, "Suite: stable\n")
	fmt.Fprintf(&rel, "Codename: stable\n")
	fmt.Fprintf(&rel, "Date: %s\n", now.Format("Mon, 02 Jan 2006 15:04:05 UTC"))
	fmt.Fprintf(&rel, "Architectures: %s\n", strings.Join(arches, " "))
	fmt.Fprintf(&rel, "Components: main\n")
	fmt.Fprintf(&rel, "Description: Official 23step signed APT repository\n")

	type hashRow struct {
		relPath string
		size    int
		md5     string
		sha1    string
		sha256  string
		sha512  string
	}
	rows := make([]hashRow, 0, len(releaseFiles))
	for _, rf := range releaseFiles {
		m, s1, s256, s512 := hashBytesAll(rf.data)
		rows = append(rows, hashRow{
			relPath: rf.relPath,
			size:    len(rf.data),
			md5:     m,
			sha1:    s1,
			sha256:  s256,
			sha512:  s512,
		})
	}

	rel.WriteString("MD5Sum:\n")
	for _, r := range rows {
		fmt.Fprintf(&rel, " %s %d %s\n", r.md5, r.size, r.relPath)
	}
	rel.WriteString("SHA1:\n")
	for _, r := range rows {
		fmt.Fprintf(&rel, " %s %d %s\n", r.sha1, r.size, r.relPath)
	}
	rel.WriteString("SHA256:\n")
	for _, r := range rows {
		fmt.Fprintf(&rel, " %s %d %s\n", r.sha256, r.size, r.relPath)
	}
	rel.WriteString("SHA512:\n")
	for _, r := range rows {
		fmt.Fprintf(&rel, " %s %d %s\n", r.sha512, r.size, r.relPath)
	}

	releaseBytes := rel.Bytes()
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(distDir, "Release"), releaseBytes, 0o644); err != nil {
		return err
	}

	if signer != nil {
		detached, err := ArmoredDetachSign(signer, releaseBytes)
		if err != nil {
			return fmt.Errorf("sign Release.gpg: %w", err)
		}
		if err := os.WriteFile(filepath.Join(distDir, "Release.gpg"), detached, 0o644); err != nil {
			return err
		}
		inRelease, err := Clearsign(signer, releaseBytes)
		if err != nil {
			return fmt.Errorf("sign InRelease: %w", err)
		}
		if err := os.WriteFile(filepath.Join(distDir, "InRelease"), inRelease, 0o644); err != nil {
			return err
		}
	}
	return nil
}
