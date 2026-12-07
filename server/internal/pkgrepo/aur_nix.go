package pkgrepo

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// hexToNixSRI converts a 64-char hex SHA-256 string into Nix SRI format ("sha256-<base64>").
func hexToNixSRI(hexSum string) string {
	b, err := hex.DecodeString(strings.TrimSpace(hexSum))
	if err != nil || len(b) != 32 {
		return "sha256-" + strings.TrimSpace(hexSum)
	}
	return "sha256-" + base64.StdEncoding.EncodeToString(b)
}

// RenderAURCLIDefs generates a pinned Arch Linux AUR PKGBUILD and matching .SRCINFO
// for the `23step-bin` package (installing /usr/bin/23step and /usr/bin/23step-mcp).
func RenderAURCLIDefs(baseURL, version, releaseID, amd64SHA, arm64SHA string) (string, string) {
	baseURL = strings.TrimRight(baseURL, "/")
	pkgver := strings.ReplaceAll(version, "-", ".")

	var pb strings.Builder
	pb.WriteString("# Maintainer: 23step <konradjanica@23step.com>\n")
	pb.WriteString("pkgname=23step-bin\n")
	fmt.Fprintf(&pb, "pkgver=%s\n", pkgver)
	pb.WriteString("pkgrel=1\n")
	pb.WriteString("pkgdesc='CLI, browser/X11 capture daemon, and local MCP server for 23step'\n")
	pb.WriteString("arch=('x86_64' 'aarch64')\n")
	pb.WriteString("url='https://23step.com'\n")
	pb.WriteString("license=('Apache-2.0')\n")
	pb.WriteString("provides=('23step' '23step-mcp')\n")
	pb.WriteString("conflicts=('23step')\n")
	if amd64SHA != "" {
		fmt.Fprintf(&pb, "source_x86_64=(\"%s/dist/releases/%s/23step_%s_linux_amd64.tar.gz\")\n", baseURL, releaseID, releaseID)
		fmt.Fprintf(&pb, "sha256sums_x86_64=('%s')\n", amd64SHA)
	}
	if arm64SHA != "" {
		fmt.Fprintf(&pb, "source_aarch64=(\"%s/dist/releases/%s/23step_%s_linux_arm64.tar.gz\")\n", baseURL, releaseID, releaseID)
		fmt.Fprintf(&pb, "sha256sums_aarch64=('%s')\n", arm64SHA)
	}
	pb.WriteString("\npackage() {\n")
	pb.WriteString("  install -Dm755 \"${srcdir}/23step\" \"${pkgdir}/usr/bin/23step\"\n")
	pb.WriteString("  if [ -f \"${srcdir}/23step-mcp\" ]; then\n")
	pb.WriteString("    install -Dm755 \"${srcdir}/23step-mcp\" \"${pkgdir}/usr/bin/23step-mcp\"\n")
	pb.WriteString("  fi\n")
	pb.WriteString("  install -dm755 \"${pkgdir}/usr/share/23step\"\n")
	pb.WriteString("  printf 'pacman\\n' > \"${pkgdir}/usr/share/23step/.package-manager\"\n")
	pb.WriteString("  chmod 644 \"${pkgdir}/usr/share/23step/.package-manager\"\n")
	pb.WriteString("}\n")

	var si strings.Builder
	si.WriteString("pkgbase = 23step-bin\n")
	si.WriteString("\tpkgdesc = CLI, browser/X11 capture daemon, and local MCP server for 23step\n")
	fmt.Fprintf(&si, "\tpkgver = %s\n", pkgver)
	si.WriteString("\tpkgrel = 1\n")
	si.WriteString("\turl = https://23step.com\n")
	si.WriteString("\tarch = x86_64\n")
	si.WriteString("\tarch = aarch64\n")
	si.WriteString("\tlicense = Apache-2.0\n")
	si.WriteString("\tprovides = 23step\n")
	si.WriteString("\tprovides = 23step-mcp\n")
	si.WriteString("\tconflicts = 23step\n")
	if amd64SHA != "" {
		fmt.Fprintf(&si, "\tsource_x86_64 = %s/dist/releases/%s/23step_%s_linux_amd64.tar.gz\n", baseURL, releaseID, releaseID)
		fmt.Fprintf(&si, "\tsha256sums_x86_64 = %s\n", amd64SHA)
	}
	if arm64SHA != "" {
		fmt.Fprintf(&si, "\tsource_aarch64 = %s/dist/releases/%s/23step_%s_linux_arm64.tar.gz\n", baseURL, releaseID, releaseID)
		fmt.Fprintf(&si, "\tsha256sums_aarch64 = %s\n", arm64SHA)
	}
	si.WriteString("\npkgname = 23step-bin\n")

	return pb.String(), si.String()
}

// RenderAUROverlayDefs generates a pinned Arch Linux AUR PKGBUILD and .SRCINFO
// for the `23step-overlay-bin` desktop HUD package.
func RenderAUROverlayDefs(baseURL, version, releaseID, amd64SHA, arm64SHA string) (string, string) {
	baseURL = strings.TrimRight(baseURL, "/")
	pkgver := strings.ReplaceAll(version, "-", ".")

	var pb strings.Builder
	pb.WriteString("# Maintainer: 23step <konradjanica@23step.com>\n")
	pb.WriteString("pkgname=23step-overlay-bin\n")
	fmt.Fprintf(&pb, "pkgver=%s\n", pkgver)
	pb.WriteString("pkgrel=1\n")
	pb.WriteString("pkgdesc='Floating desktop overlay HUD for live 23step cloud and local AI coding agents'\n")
	pb.WriteString("arch=('x86_64' 'aarch64')\n")
	pb.WriteString("url='https://23step.com/getting-started/desktop-overlay'\n")
	pb.WriteString("license=('Apache-2.0')\n")
	pb.WriteString("depends=('gtk3' 'nss' 'alsa-lib' 'libxss' 'libsecret')\n")
	pb.WriteString("provides=('23step-overlay')\n")
	pb.WriteString("conflicts=('23step-overlay')\n")
	pb.WriteString("options=('!strip')\n")
	if amd64SHA != "" {
		fmt.Fprintf(&pb, "source_x86_64=(\"%s/dist/releases/%s/23step-overlay_%s_linux_amd64.tar.gz\")\n", baseURL, releaseID, releaseID)
		fmt.Fprintf(&pb, "sha256sums_x86_64=('%s')\n", amd64SHA)
	}
	if arm64SHA != "" {
		fmt.Fprintf(&pb, "source_aarch64=(\"%s/dist/releases/%s/23step-overlay_%s_linux_arm64.tar.gz\")\n", baseURL, releaseID, releaseID)
		fmt.Fprintf(&pb, "sha256sums_aarch64=('%s')\n", arm64SHA)
	}
	pb.WriteString("\npackage() {\n")
	pb.WriteString("  install -dm755 \"${pkgdir}/opt\" \"${pkgdir}/usr/bin\" \"${pkgdir}/usr/share/applications\"\n")
	pb.WriteString("  cp -a \"${srcdir}/23step-overlay\" \"${pkgdir}/opt/23step-overlay\"\n")
	pb.WriteString("  printf 'pacman\\n' > \"${pkgdir}/opt/23step-overlay/.23step-package-manager\"\n")
	pb.WriteString("  ln -sf /opt/23step-overlay/23step-overlay \"${pkgdir}/usr/bin/23step-overlay\"\n")
	pb.WriteString("  cat > \"${pkgdir}/usr/share/applications/23step-overlay.desktop\" <<'EOF'\n")
	pb.WriteString(desktopEntryTemplate)
	pb.WriteString("EOF\n")
	pb.WriteString("}\n")

	var si strings.Builder
	si.WriteString("pkgbase = 23step-overlay-bin\n")
	si.WriteString("\tpkgdesc = Floating desktop overlay HUD for live 23step cloud and local AI coding agents\n")
	fmt.Fprintf(&si, "\tpkgver = %s\n", pkgver)
	si.WriteString("\tpkgrel = 1\n")
	si.WriteString("\turl = https://23step.com/getting-started/desktop-overlay\n")
	si.WriteString("\tarch = x86_64\n")
	si.WriteString("\tarch = aarch64\n")
	si.WriteString("\tlicense = Apache-2.0\n")
	si.WriteString("\tdepends = gtk3\n")
	si.WriteString("\tdepends = nss\n")
	si.WriteString("\tdepends = alsa-lib\n")
	si.WriteString("\tdepends = libxss\n")
	si.WriteString("\tdepends = libsecret\n")
	si.WriteString("\tprovides = 23step-overlay\n")
	si.WriteString("\tconflicts = 23step-overlay\n")
	si.WriteString("\toptions = !strip\n")
	if amd64SHA != "" {
		fmt.Fprintf(&si, "\tsource_x86_64 = %s/dist/releases/%s/23step-overlay_%s_linux_amd64.tar.gz\n", baseURL, releaseID, releaseID)
		fmt.Fprintf(&si, "\tsha256sums_x86_64 = %s\n", amd64SHA)
	}
	if arm64SHA != "" {
		fmt.Fprintf(&si, "\tsource_aarch64 = %s/dist/releases/%s/23step-overlay_%s_linux_arm64.tar.gz\n", baseURL, releaseID, releaseID)
		fmt.Fprintf(&si, "\tsha256sums_aarch64 = %s\n", arm64SHA)
	}
	si.WriteString("\npkgname = 23step-overlay-bin\n")

	return pb.String(), si.String()
}

// RenderNixFlake generates a pinned Nix flake (`flake.nix`) covering macOS and
// Linux (arm64 + x86_64) using immutable release tarballs and SRI SHA-256 hashes.
func RenderNixFlake(baseURL, version, releaseID string, shaByTarget map[string]string) string {
	baseURL = strings.TrimRight(baseURL, "/")
	type nixTarget struct {
		nixSystem string
		key       string
		goos      string
		goarch    string
	}
	ordered := []nixTarget{
		{"aarch64-darwin", "darwin_arm64", "darwin", "arm64"},
		{"x86_64-darwin", "darwin_amd64", "darwin", "amd64"},
		{"x86_64-linux", "linux_amd64", "linux", "amd64"},
		{"aarch64-linux", "linux_arm64", "linux", "arm64"},
	}

	var b strings.Builder
	b.WriteString("{\n")
	b.WriteString("  description = \"23step CLI, capture daemon, and local MCP server\";\n\n")
	b.WriteString("  inputs.nixpkgs.url = \"github:NixOS/nixpkgs/nixos-unstable\";\n\n")
	b.WriteString("  outputs = { self, nixpkgs }:\n")
	b.WriteString("    let\n")
	fmt.Fprintf(&b, "      version = %q;\n", version)
	b.WriteString("      sources = {\n")
	var systems []string
	for _, t := range ordered {
		sha := shaByTarget[t.key]
		if sha == "" {
			continue
		}
		systems = append(systems, fmt.Sprintf("%q", t.nixSystem))
		fmt.Fprintf(&b, "        %q = {\n", t.nixSystem)
		fmt.Fprintf(&b, "          url = \"%s/dist/releases/%s/23step_%s_%s_%s.tar.gz\";\n", baseURL, releaseID, releaseID, t.goos, t.goarch)
		fmt.Fprintf(&b, "          hash = %q;\n", hexToNixSRI(sha))
		b.WriteString("        };\n")
	}
	b.WriteString("      };\n")
	fmt.Fprintf(&b, "      systems = [ %s ];\n", strings.Join(systems, " "))
	b.WriteString("      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f system);\n")
	b.WriteString("    in\n")
	b.WriteString("    {\n")
	b.WriteString("      packages = forAllSystems (system:\n")
	b.WriteString("        let\n")
	b.WriteString("          pkgs = import nixpkgs { inherit system; };\n")
	b.WriteString("          srcInfo = sources.${system};\n")
	b.WriteString("          pkg = pkgs.stdenvNoCC.mkDerivation {\n")
	b.WriteString("            pname = \"23step\";\n")
	b.WriteString("            inherit version;\n")
	b.WriteString("            src = pkgs.fetchurl {\n")
	b.WriteString("              inherit (srcInfo) url hash;\n")
	b.WriteString("            };\n")
	b.WriteString("            sourceRoot = \".\";\n")
	b.WriteString("            dontConfigure = true;\n")
	b.WriteString("            dontBuild = true;\n")
	b.WriteString("            installPhase = ''\n")
	b.WriteString("              runHook preInstall\n")
	b.WriteString("              install -Dm755 23step $out/bin/23step\n")
	b.WriteString("              if [ -f 23step-mcp ]; then\n")
	b.WriteString("                install -Dm755 23step-mcp $out/bin/23step-mcp\n")
	b.WriteString("              fi\n")
	b.WriteString("              mkdir -p $out/share/23step\n")
	b.WriteString("              printf 'nix\\n' > $out/share/23step/.package-manager\n")
	b.WriteString("              runHook postInstall\n")
	b.WriteString("            '';\n")
	b.WriteString("            meta = with pkgs.lib; {\n")
	b.WriteString("              description = \"23step CLI, capture daemon, and local MCP server\";\n")
	b.WriteString("              homepage = \"https://23step.com\";\n")
	b.WriteString("              license = licenses.asl20;\n")
	b.WriteString("              platforms = systems;\n")
	b.WriteString("            };\n")
	b.WriteString("          };\n")
	b.WriteString("        in\n")
	b.WriteString("        {\n")
	b.WriteString("          default = pkg;\n")
	b.WriteString("          step23 = pkg;\n")
	b.WriteString("        });\n")
	b.WriteString("    };\n")
	b.WriteString("}\n")
	return b.String()
}
