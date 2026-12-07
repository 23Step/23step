package pkgrepo

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/google/rpmpack"
)

// RPMSpec defines metadata and contents for building one signed .rpm package.
type RPMSpec struct {
	Name        string
	Version     string // must not contain '-' or '+'
	Release     string
	Arch        string // "x86_64" or "aarch64"
	Summary     string
	Description string
	License     string
	Vendor      string
	Packager    string
	URL         string
	Group       string
	Requires    []string
	Provides    []string
	Files       []PackageFile
	BuildTime   time.Time
}

// RPMBuilt holds a built .rpm package and metadata needed to render repodata/.
type RPMBuilt struct {
	Spec          RPMSpec
	RelPath       string // relative to RPM repo root, e.g. "packages/23step-0.2.0-1.x86_64.rpm"
	Size          int64
	InstalledSize int64
	ArchiveSize   int64
	SHA256        string
	HeaderStart   int64
	HeaderEnd     int64
	RawBytes      []byte
}

// systemRPMDirs lists standard FHS directories owned by the distro's filesystem
// package; owning them in a third-party RPM causes installation conflicts on Fedora/RHEL.
var systemRPMDirs = map[string]bool{
	"/":                                  true,
	"/usr":                               true,
	"/usr/bin":                           true,
	"/usr/lib":                           true,
	"/usr/local":                         true,
	"/usr/local/bin":                     true,
	"/usr/share":                         true,
	"/usr/share/applications":            true,
	"/usr/share/icons":                   true,
	"/usr/share/icons/hicolor":           true,
	"/usr/share/icons/hicolor/512x512":   true,
	"/usr/share/icons/hicolor/512x512/apps": true,
	"/opt":                               true,
	"/etc":                               true,
}

// BuildRPM constructs a valid .rpm package (signed with OpenPGP RSAHEADER + PGP
// signature tags when signer != nil).
func BuildRPM(spec RPMSpec, signer *openpgp.Entity) (*RPMBuilt, error) {
	if spec.Name == "" || spec.Version == "" || spec.Release == "" || spec.Arch == "" {
		return nil, fmt.Errorf("invalid rpm spec: name, version, release, and arch are required")
	}
	if spec.License == "" {
		spec.License = "Proprietary"
	}
	if spec.Vendor == "" {
		spec.Vendor = "23step"
	}
	if spec.Packager == "" {
		spec.Packager = "23step <konradjanica@23step.com>"
	}
	if spec.URL == "" {
		spec.URL = "https://23step.com"
	}
	if spec.Group == "" {
		spec.Group = "Development/Tools"
	}
	mtime := spec.BuildTime.UTC()
	if mtime.IsZero() {
		mtime = time.Now().UTC()
	}

	var reqs rpmpack.Relations
	for _, r := range spec.Requires {
		if err := reqs.Set(r); err != nil {
			return nil, fmt.Errorf("invalid rpm require %q: %w", r, err)
		}
	}
	var provs rpmpack.Relations
	for _, p := range spec.Provides {
		if err := provs.Set(p); err != nil {
			return nil, fmt.Errorf("invalid rpm provide %q: %w", p, err)
		}
	}

	rpm, err := rpmpack.NewRPM(rpmpack.RPMMetaData{
		Name:        spec.Name,
		Summary:     spec.Summary,
		Description: spec.Description,
		Version:     spec.Version,
		Release:     spec.Release,
		Arch:        spec.Arch,
		OS:          "linux",
		Vendor:      spec.Vendor,
		URL:         spec.URL,
		Packager:    spec.Packager,
		Group:       spec.Group,
		Licence:     spec.License,
		BuildHost:   "build.23step.com",
		BuildTime:   mtime,
		Compressor:  "gzip",
		Requires:    reqs,
		Provides:    provs,
	})
	if err != nil {
		return nil, fmt.Errorf("create rpm builder: %w", err)
	}
	if signer != nil {
		rpm.SetPGPSigner(func(data []byte) ([]byte, error) {
			return BinaryDetachSign(signer, data)
		})
	}

	var installedSize int64
	var archiveSize int64
	for _, f := range spec.Files {
		clean := path.Clean("/" + f.Path)
		if f.IsDir {
			if systemRPMDirs[clean] {
				continue
			}
			mode := uint(f.Mode)
			if mode == 0 {
				mode = 0o755
			}
			rpm.AddFile(rpmpack.RPMFile{
				Name:  clean,
				Mode:  0o40000 | (mode & 0o7777),
				Owner: "root",
				Group: "root",
				MTime: uint32(mtime.Unix()),
			})
			continue
		}
		if f.LinkTarget != "" {
			rpm.AddFile(rpmpack.RPMFile{
				Name:  clean,
				Body:  []byte(f.LinkTarget),
				Mode:  0o120777,
				Owner: "root",
				Group: "root",
				MTime: uint32(mtime.Unix()),
			})
			archiveSize += int64(len(f.LinkTarget)) + 128
			continue
		}
		mode := uint(f.Mode)
		if mode == 0 {
			mode = 0o644
		}
		rpm.AddFile(rpmpack.RPMFile{
			Name:  clean,
			Body:  f.Body,
			Mode:  0o100000 | (mode & 0o7777),
			Owner: "root",
			Group: "root",
			MTime: uint32(mtime.Unix()),
		})
		installedSize += int64(len(f.Body))
		archiveSize += int64(len(f.Body)) + 128
	}

	var buf bytes.Buffer
	if err := rpm.Write(&buf); err != nil {
		return nil, fmt.Errorf("write rpm %s: %w", spec.Name, err)
	}
	raw := buf.Bytes()
	hStart, hEnd, err := ExtractRPMHeaderRange(raw)
	if err != nil {
		return nil, fmt.Errorf("inspect rpm header range: %w", err)
	}
	sum := sha256.Sum256(raw)
	fileName := fmt.Sprintf("%s-%s-%s.%s.rpm", spec.Name, spec.Version, spec.Release, spec.Arch)

	return &RPMBuilt{
		Spec:          spec,
		RelPath:       path.Join("packages", fileName),
		Size:          int64(len(raw)),
		InstalledSize: installedSize,
		ArchiveSize:   archiveSize,
		SHA256:        hex.EncodeToString(sum[:]),
		HeaderStart:   hStart,
		HeaderEnd:     hEnd,
		RawBytes:      raw,
	}, nil
}

// ExtractRPMHeaderRange parses the RPM binary lead + signature header + main
// header to compute exact byte offsets for <rpm:header-range> in primary.xml.
func ExtractRPMHeaderRange(rpmBytes []byte) (start, end int64, err error) {
	const leadLen = 96
	if len(rpmBytes) < leadLen+16 {
		return 0, 0, errors.New("rpm too short")
	}
	if rpmBytes[0] != 0xed || rpmBytes[1] != 0xab || rpmBytes[2] != 0xee || rpmBytes[3] != 0xdb {
		return 0, 0, errors.New("invalid rpm lead magic")
	}
	sigLen, err := rpmHeaderLen(rpmBytes[leadLen:])
	if err != nil {
		return 0, 0, fmt.Errorf("parse rpm signature header: %w", err)
	}
	pad := (8 - sigLen%8) % 8
	start = leadLen + sigLen + pad
	if int64(len(rpmBytes)) < start+16 {
		return 0, 0, errors.New("rpm truncated before main header")
	}
	mainLen, err := rpmHeaderLen(rpmBytes[start:])
	if err != nil {
		return 0, 0, fmt.Errorf("parse rpm main header: %w", err)
	}
	return start, start + mainLen, nil
}

func rpmHeaderLen(b []byte) (int64, error) {
	if len(b) < 16 {
		return 0, errors.New("header shorter than 16 bytes")
	}
	if b[0] != 0x8e || b[1] != 0xad || b[2] != 0xe8 || b[3] != 0x01 {
		return 0, errors.New("invalid rpm header magic")
	}
	nindex := int64(binary.BigEndian.Uint32(b[8:12]))
	hsize := int64(binary.BigEndian.Uint32(b[12:16]))
	return 16 + nindex*16 + hsize, nil
}

// WriteRPMRepo writes all .rpm packages, repodata/{primary,filelists,other}.xml.gz,
// repodata/repomd.xml, and (when signer != nil) repodata/repomd.xml.asc.
func WriteRPMRepo(rpmRoot string, rpms []*RPMBuilt, signer *openpgp.Entity, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()

	sorted := make([]*RPMBuilt, len(rpms))
	copy(sorted, rpms)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Spec.Name != sorted[j].Spec.Name {
			return sorted[i].Spec.Name < sorted[j].Spec.Name
		}
		return sorted[i].Spec.Arch < sorted[j].Spec.Arch
	})

	for _, p := range sorted {
		dest := filepath.Join(rpmRoot, filepath.FromSlash(p.RelPath))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dest, p.RawBytes, 0o644); err != nil {
			return err
		}
	}

	primaryXML := renderPrimaryXML(sorted, now)
	filelistsXML := renderFilelistsXML(sorted)
	otherXML := renderOtherXML(sorted)

	repodataDir := filepath.Join(rpmRoot, "repodata")
	if err := os.MkdirAll(repodataDir, 0o755); err != nil {
		return err
	}

	type repomdEntry struct {
		kind     string
		href     string
		openData []byte
		gzData   []byte
	}
	entries := make([]repomdEntry, 0, 3)
	for _, item := range []struct {
		kind string
		name string
		data []byte
	}{
		{"primary", "primary.xml.gz", primaryXML},
		{"filelists", "filelists.xml.gz", filelistsXML},
		{"other", "other.xml.gz", otherXML},
	} {
		var gzBuf bytes.Buffer
		gz, err := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression)
		if err != nil {
			return err
		}
		if _, err := gz.Write(item.data); err != nil {
			return err
		}
		if err := gz.Close(); err != nil {
			return err
		}
		gzBytes := gzBuf.Bytes()
		if err := os.WriteFile(filepath.Join(repodataDir, item.name), gzBytes, 0o644); err != nil {
			return err
		}
		entries = append(entries, repomdEntry{
			kind:     item.kind,
			href:     path.Join("repodata", item.name),
			openData: item.data,
			gzData:   gzBytes,
		})
	}

	var repomd bytes.Buffer
	repomd.WriteString(xml.Header)
	repomd.WriteString(`<repomd xmlns="http://linux.duke.edu/metadata/repo" xmlns:rpm="http://linux.duke.edu/metadata/rpm">` + "\n")
	fmt.Fprintf(&repomd, "  <revision>%d</revision>\n", now.Unix())
	for _, e := range entries {
		sumGz := sha256.Sum256(e.gzData)
		sumOpen := sha256.Sum256(e.openData)
		fmt.Fprintf(&repomd, "  <data type=%q>\n", e.kind)
		fmt.Fprintf(&repomd, "    <checksum type=\"sha256\">%x</checksum>\n", sumGz)
		fmt.Fprintf(&repomd, "    <open-checksum type=\"sha256\">%x</open-checksum>\n", sumOpen)
		fmt.Fprintf(&repomd, "    <location href=%q/>\n", e.href)
		fmt.Fprintf(&repomd, "    <timestamp>%d</timestamp>\n", now.Unix())
		fmt.Fprintf(&repomd, "    <size>%d</size>\n", len(e.gzData))
		fmt.Fprintf(&repomd, "    <open-size>%d</open-size>\n", len(e.openData))
		repomd.WriteString("  </data>\n")
	}
	repomd.WriteString("</repomd>\n")

	repomdBytes := repomd.Bytes()
	if err := os.WriteFile(filepath.Join(repodataDir, "repomd.xml"), repomdBytes, 0o644); err != nil {
		return err
	}
	if signer != nil {
		sig, err := ArmoredDetachSign(signer, repomdBytes)
		if err != nil {
			return fmt.Errorf("sign repomd.xml.asc: %w", err)
		}
		if err := os.WriteFile(filepath.Join(repodataDir, "repomd.xml.asc"), sig, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func xmlEsc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func renderPrimaryXML(rpms []*RPMBuilt, now time.Time) []byte {
	var b bytes.Buffer
	b.WriteString(xml.Header)
	fmt.Fprintf(&b, `<metadata xmlns="http://linux.duke.edu/metadata/common" xmlns:rpm="http://linux.duke.edu/metadata/rpm" packages="%d">`+"\n", len(rpms))
	for _, p := range rpms {
		bt := p.Spec.BuildTime.UTC()
		if bt.IsZero() {
			bt = now
		}
		b.WriteString("  <package type=\"rpm\">\n")
		fmt.Fprintf(&b, "    <name>%s</name>\n", xmlEsc(p.Spec.Name))
		fmt.Fprintf(&b, "    <arch>%s</arch>\n", xmlEsc(p.Spec.Arch))
		fmt.Fprintf(&b, "    <version epoch=\"0\" ver=%q rel=%q/>\n", p.Spec.Version, p.Spec.Release)
		fmt.Fprintf(&b, "    <checksum type=\"sha256\" pkgid=\"YES\">%s</checksum>\n", p.SHA256)
		fmt.Fprintf(&b, "    <summary>%s</summary>\n", xmlEsc(p.Spec.Summary))
		fmt.Fprintf(&b, "    <description>%s</description>\n", xmlEsc(p.Spec.Description))
		fmt.Fprintf(&b, "    <packager>%s</packager>\n", xmlEsc(p.Spec.Packager))
		fmt.Fprintf(&b, "    <url>%s</url>\n", xmlEsc(p.Spec.URL))
		fmt.Fprintf(&b, "    <time file=\"%d\" build=\"%d\"/>\n", now.Unix(), bt.Unix())
		fmt.Fprintf(&b, "    <size package=\"%d\" installed=\"%d\" archive=\"%d\"/>\n", p.Size, p.InstalledSize, p.ArchiveSize)
		fmt.Fprintf(&b, "    <location href=%q/>\n", p.RelPath)
		b.WriteString("    <format>\n")
		fmt.Fprintf(&b, "      <rpm:license>%s</rpm:license>\n", xmlEsc(p.Spec.License))
		fmt.Fprintf(&b, "      <rpm:vendor>%s</rpm:vendor>\n", xmlEsc(p.Spec.Vendor))
		fmt.Fprintf(&b, "      <rpm:group>%s</rpm:group>\n", xmlEsc(p.Spec.Group))
		fmt.Fprintf(&b, "      <rpm:buildhost>build.23step.com</rpm:buildhost>\n")
		fmt.Fprintf(&b, "      <rpm:sourcerpm>%s-%s-%s.src.rpm</rpm:sourcerpm>\n", xmlEsc(p.Spec.Name), xmlEsc(p.Spec.Version), xmlEsc(p.Spec.Release))
		fmt.Fprintf(&b, "      <rpm:header-range start=\"%d\" end=\"%d\"/>\n", p.HeaderStart, p.HeaderEnd)
		b.WriteString("      <rpm:provides>\n")
		fmt.Fprintf(&b, "        <rpm:entry name=%q flags=\"EQ\" epoch=\"0\" ver=%q rel=%q/>\n", p.Spec.Name, p.Spec.Version, p.Spec.Release)
		for _, prov := range p.Spec.Provides {
			fmt.Fprintf(&b, "        <rpm:entry name=%q/>\n", prov)
		}
		b.WriteString("      </rpm:provides>\n")
		if len(p.Spec.Requires) > 0 {
			b.WriteString("      <rpm:requires>\n")
			for _, req := range p.Spec.Requires {
				fmt.Fprintf(&b, "        <rpm:entry name=%q/>\n", req)
			}
			b.WriteString("      </rpm:requires>\n")
		}
		for _, f := range p.Spec.Files {
			clean := path.Clean("/" + f.Path)
			if strings.HasPrefix(clean, "/usr/bin/") || strings.HasPrefix(clean, "/bin/") || strings.HasPrefix(clean, "/etc/") {
				fmt.Fprintf(&b, "      <file>%s</file>\n", xmlEsc(clean))
			}
		}
		b.WriteString("    </format>\n")
		b.WriteString("  </package>\n")
	}
	b.WriteString("</metadata>\n")
	return b.Bytes()
}

func renderFilelistsXML(rpms []*RPMBuilt) []byte {
	var b bytes.Buffer
	b.WriteString(xml.Header)
	fmt.Fprintf(&b, `<filelists xmlns="http://linux.duke.edu/metadata/filelists" packages="%d">`+"\n", len(rpms))
	for _, p := range rpms {
		fmt.Fprintf(&b, "  <package pkgid=%q name=%q arch=%q>\n", p.SHA256, p.Spec.Name, p.Spec.Arch)
		fmt.Fprintf(&b, "    <version epoch=\"0\" ver=%q rel=%q/>\n", p.Spec.Version, p.Spec.Release)
		for _, f := range p.Spec.Files {
			clean := path.Clean("/" + f.Path)
			if f.IsDir {
				if systemRPMDirs[clean] {
					continue
				}
				fmt.Fprintf(&b, "    <file type=\"dir\">%s</file>\n", xmlEsc(clean))
			} else {
				fmt.Fprintf(&b, "    <file>%s</file>\n", xmlEsc(clean))
			}
		}
		b.WriteString("  </package>\n")
	}
	b.WriteString("</filelists>\n")
	return b.Bytes()
}

func renderOtherXML(rpms []*RPMBuilt) []byte {
	var b bytes.Buffer
	b.WriteString(xml.Header)
	fmt.Fprintf(&b, `<otherdata xmlns="http://linux.duke.edu/metadata/other" packages="%d">`+"\n", len(rpms))
	for _, p := range rpms {
		fmt.Fprintf(&b, "  <package pkgid=%q name=%q arch=%q>\n", p.SHA256, p.Spec.Name, p.Spec.Arch)
		fmt.Fprintf(&b, "    <version epoch=\"0\" ver=%q rel=%q/>\n", p.Spec.Version, p.Spec.Release)
		b.WriteString("  </package>\n")
	}
	b.WriteString("</otherdata>\n")
	return b.Bytes()
}
