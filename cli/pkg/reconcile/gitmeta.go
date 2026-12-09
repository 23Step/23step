package reconcile

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type gitMeta struct {
	Workspace string
	Repo      string
	Branch    string
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func cleanWorkspaceURI(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		if u, err := url.Parse(s); err == nil && u.Path != "" {
			p := u.Path
			if unesc, uerr := url.PathUnescape(p); uerr == nil {
				p = unesc
			}
			host := u.Host
			if unescHost, herr := url.PathUnescape(host); herr == nil {
				host = unescHost
			}
			// Windows 2-slash file://C:/... URIs parse the drive letter as u.Host.
			if len(host) == 2 && host[1] == ':' && isASCIIAlpha(host[0]) {
				p = host + p
			} else if len(p) >= 3 && p[0] == '/' && p[2] == ':' && isASCIIAlpha(p[1]) {
				// Windows file:///C:/... handling.
				p = p[1:]
			}
			return filepath.Clean(p)
		}
		trimmed := s[len("file://"):]
		if unesc, uerr := url.PathUnescape(trimmed); uerr == nil {
			trimmed = unesc
		}
		if len(trimmed) >= 3 && trimmed[0] == '/' && trimmed[2] == ':' && isASCIIAlpha(trimmed[1]) {
			trimmed = trimmed[1:]
		}
		return filepath.Clean(trimmed)
	}
	return filepath.Clean(s)
}

func normalizeRepoURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.TrimSuffix(s, ".git")
	s = strings.TrimRight(s, "/")

	// Handle scp-style git@github.com:owner/repo
	if idx := strings.Index(s, "@"); idx >= 0 && !strings.Contains(s, "://") {
		afterAt := s[idx+1:]
		if colon := strings.Index(afterAt, ":"); colon > 0 && colon+1 < len(afterAt) {
			pathPart := strings.TrimLeft(afterAt[colon+1:], "/")
			if pathPart != "" {
				return pathPart
			}
		}
	}

	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			p := strings.Trim(u.Path, "/")
			if p != "" {
				parts := strings.Split(p, "/")
				if len(parts) >= 2 {
					return strings.Join(parts[len(parts)-2:], "/")
				}
				return p
			}
		}
	}
	return s
}

func resolveGitMetaCached(rawWorkspace string, cache map[string]gitMeta) gitMeta {
	ws := cleanWorkspaceURI(rawWorkspace)
	if ws == "" || ws == "." {
		return gitMeta{}
	}
	if cache != nil {
		if hit, ok := cache[ws]; ok {
			return hit
		}
	}
	out := resolveGitMeta(ws)
	if cache != nil {
		cache[ws] = out
	}
	return out
}

func resolveGitMeta(ws string) gitMeta {
	out := gitMeta{Workspace: ws}
	cur := ws
	for depth := 0; depth < 7 && cur != "" && cur != "/" && cur != "."; depth++ {
		dotGit := filepath.Join(cur, ".git")
		fi, err := os.Stat(dotGit)
		if err == nil {
			gitDir := dotGit
			commonDir := dotGit
			if !fi.IsDir() {
				// Git worktree or submodule `.git` file: `gitdir: /path/to/.git/worktrees/foo`
				if raw, rerr := os.ReadFile(dotGit); rerr == nil {
					line := strings.TrimSpace(string(raw))
					if strings.HasPrefix(strings.ToLower(line), "gitdir:") {
						target := strings.TrimSpace(line[len("gitdir:"):])
						if !filepath.IsAbs(target) {
							target = filepath.Join(cur, target)
						}
						gitDir = filepath.Clean(target)
						commonDir = gitDir
						if cdRaw, cerr := os.ReadFile(filepath.Join(gitDir, "commondir")); cerr == nil {
							cdRel := strings.TrimSpace(string(cdRaw))
							if cdRel != "" {
								if !filepath.IsAbs(cdRel) {
									commonDir = filepath.Clean(filepath.Join(gitDir, cdRel))
								} else {
									commonDir = filepath.Clean(cdRel)
								}
							}
						}
					}
				}
			}
			out.Branch = readGitHeadBranch(filepath.Join(gitDir, "HEAD"))
			out.Repo = readGitOriginRepo(filepath.Join(commonDir, "config"))
			if out.Repo == "" {
				out.Repo = filepath.Base(cur)
			}
			return out
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return out
}

func readGitHeadBranch(headPath string) string {
	raw, err := os.ReadFile(headPath)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	if strings.HasPrefix(line, "ref:") {
		ref := strings.TrimSpace(strings.TrimPrefix(line, "ref:"))
		for _, pfx := range []string{"refs/heads/", "refs/remotes/origin/", "refs/tags/"} {
			if strings.HasPrefix(ref, pfx) {
				return strings.TrimPrefix(ref, pfx)
			}
		}
		return ref
	}
	if len(line) >= 7 {
		if len(line) > 12 {
			return line[:12]
		}
		return line
	}
	return ""
}

func readGitOriginRepo(configPath string) string {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(raw), "\n")
	inOrigin := false
	inAnyRemote := false
	var fallbackURL string
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			inOrigin = sec == `remote "origin"`
			inAnyRemote = strings.HasPrefix(sec, `remote "`)
			continue
		}
		if !inOrigin && !inAnyRemote {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:eq]))
		if key != "url" {
			continue
		}
		val := strings.Trim(strings.TrimSpace(line[eq+1:]), `"'`)
		if val == "" {
			continue
		}
		if inOrigin {
			return normalizeRepoURL(val)
		}
		if fallbackURL == "" {
			fallbackURL = val
		}
	}
	if fallbackURL != "" {
		return normalizeRepoURL(fallbackURL)
	}
	return ""
}
