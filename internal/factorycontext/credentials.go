package factorycontext

import (
	"net/url"
	"path"
	"strings"
)

// CredentialFile reports whether a context path is a known credential file or
// a directory that can contain credentials. The check is deliberately based on
// path components so it also works for nested repositories and staged assets.
// Explicit example and sample files are safe to package.
func CredentialFile(relative string) bool {
	name := strings.ToLower(strings.ReplaceAll(relative, `\`, "/"))
	name = strings.TrimPrefix(name, "./")
	parts := strings.Split(name, "/")
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if part == ".git" {
			return true
		}
	}
	base := parts[len(parts)-1]
	if strings.HasSuffix(base, ".example") || strings.HasSuffix(base, ".sample") {
		return false
	}

	for i, part := range parts {
		switch part {
		case ".aws", ".ssh":
			return true
		case ".docker":
			if i+1 < len(parts) && parts[i+1] == "config.json" {
				return true
			}
		case ".cargo":
			if i+1 < len(parts) && (parts[i+1] == "credentials" || parts[i+1] == "credentials.toml") {
				return true
			}
		case ".kube":
			if i+1 < len(parts) && parts[i+1] == "config" {
				return true
			}
		case ".config":
			if i+1 < len(parts) && parts[i+1] == "gcloud" {
				return true
			}
			if i+2 < len(parts) && parts[i+1] == "gh" && parts[i+2] == "hosts.yml" {
				return true
			}
		case ".terraform.d":
			if i+1 < len(parts) && parts[i+1] == "credentials.tfrc.json" {
				return true
			}
		}
	}

	switch base {
	case ".gitconfig", ".git-credentials", ".netrc", "_netrc", ".npmrc", ".pypirc",
		"credentials", "credentials.json", "credentials.toml", ".vault-token", ".s3cfg", ".rclone.conf",
		"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "id_x25519":
		return true
	}
	if base == ".env" || strings.HasPrefix(base, ".env.") {
		return true
	}
	return strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") ||
		strings.HasSuffix(base, ".p12") || strings.HasSuffix(base, ".pfx")
}

func credentialRootDirectory(rootName string) bool {
	switch strings.ToLower(path.Base(strings.ReplaceAll(rootName, `\`, "/"))) {
	case ".git", ".aws", ".ssh", ".docker", ".cargo", ".kube", ".config", ".terraform.d":
		return true
	default:
		return false
	}
}

func credentialPolicyPath(rootName, relative string) string {
	relative = strings.ReplaceAll(relative, `\`, "/")
	if credentialRootDirectory(rootName) {
		return path.Join(rootName, relative)
	}
	return relative
}

// CredentialFileAtRoot applies CredentialFile while retaining a selected root's
// credential-directory identity. This matters when a whole .aws or .docker
// directory is selected rather than a repository containing it.
func CredentialFileAtRoot(rootName, relative string) bool {
	return CredentialFile(credentialPolicyPath(rootName, relative))
}

// CredentialContentAtRoot is CredentialContent with the same root-aware path
// handling as CredentialFileAtRoot.
func CredentialContentAtRoot(rootName, relative string, data []byte) bool {
	return CredentialContent(credentialPolicyPath(rootName, relative), data)
}

// CredentialContent applies CredentialFile and additionally inspects
// .gitmodules for URLs containing embedded credentials. Ordinary git@host and
// ssh://git@host URLs are safe; HTTPS userinfo and other SCP users are not.
func CredentialContent(relative string, data []byte) bool {
	if CredentialFile(relative) {
		return true
	}
	name := strings.ToLower(strings.ReplaceAll(relative, `\`, "/"))
	if strings.TrimPrefix(name, "./") == ".gitmodules" || strings.HasSuffix(name, "/.gitmodules") {
		return gitmodulesCredential(data)
	}
	return false
}

func gitmodulesCredential(data []byte) bool {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "[") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.ToLower(strings.TrimSpace(key)) != "url" {
			continue
		}
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		if gitmodulesURLCredential(value) {
			return true
		}
	}
	return false
}

func gitmodulesURLCredential(value string) bool {
	if value == "" {
		return false
	}
	if schemeEnd := strings.Index(value, "://"); schemeEnd >= 0 {
		scheme := strings.ToLower(value[:schemeEnd])
		remainder := value[schemeEnd+3:]
		authorityEnd := strings.IndexAny(remainder, "/?#")
		authority := remainder
		if authorityEnd >= 0 {
			authority = remainder[:authorityEnd]
		}
		if at := strings.LastIndex(authority, "@"); at >= 0 {
			userinfo := authority[:at]
			colon := strings.Index(userinfo, ":")
			username := userinfo
			if colon >= 0 {
				username = userinfo[:colon]
			}
			// Ordinary SSH Git transport is safe. The runtime decodes the
			// username before making that exception; malformed escapes fail
			// closed. Every other userinfo form is credential-bearing.
			if scheme == "ssh" && colon < 0 {
				decoded, err := url.PathUnescape(username)
				if err == nil && decoded == "git" {
					return false
				}
			}
			return true
		}
		return false
	}
	if at := strings.Index(value, "@"); at > 0 && value[:at] != "git" {
		return true
	}
	return false
}
