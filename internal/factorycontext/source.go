package factorycontext

import (
	"net/url"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

// DefaultSkillBundlePath is used when a skill source names only a repository.
const DefaultSkillBundlePath = "skills"

// Repository is the canonical repository identity shared with workflow
// repository resolution.
type Repository = workflowrepo.Repository

// Source identifies a repository and an optional clean relative path within
// it. BundleRoot is true only for an implicit skill source: Path then names
// the skills/ bundle root, whose immediate child directories are skills.
type Source struct {
	Repo       Repository
	Path       string
	BundleRoot bool
}

// ParseSource parses a remote Git coordinate with an optional clean relative
// path. It accepts owner/repo, host/owner/repo, git@host:owner/repo, HTTPS,
// and SSH URL forms. Local paths, other URL schemes, credentials, queries,
// fragments, and unsafe paths are refused.
func ParseSource(value string) (Source, error) {
	repo, path, err := parseCoordinate(value)
	if err != nil {
		return Source{}, err
	}
	// Context manifests historically use the URL/SCP display form as the
	// canonical label for non-GitHub repositories. Keep that public contract at
	// this boundary; workflow resolution uses workflowrepo's normalized identity.
	if repo.Canonical != "" && !strings.HasPrefix(repo.Canonical, "github.com/") && repo.Display != "" {
		repo.Canonical = repo.Display
	}
	return Source{Repo: repo, Path: path}, nil
}

// ParseRepositorySource parses a repository context source. Its path may be
// empty, meaning the repository root.
func ParseRepositorySource(value string) (Source, error) {
	return ParseSource(value)
}

// ParseSkillSource parses a skill context source. With no explicit path it
// selects the repository's skills/ bundle root; an explicit path selects one
// skill directory.
func ParseSkillSource(value string) (Source, error) {
	source, err := ParseSource(value)
	if err != nil {
		return Source{}, err
	}
	if source.Path == "" {
		source.Path = DefaultSkillBundlePath
		source.BundleRoot = true
	}
	return source, nil
}

func parseCoordinate(value string) (Repository, string, error) {
	if value == "" {
		return Repository{}, "", contextSourceErrorf("context source cannot be empty")
	}
	if contextSourceHasCredentials(value) {
		return Repository{}, "", contextSourceErrorf("context source must not contain credentials")
	}
	if strings.IndexByte(value, 0) >= 0 || strings.Contains(value, `\`) ||
		strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return Repository{}, "", contextSourceErrorf("context source %q must be a clean remote Git coordinate", value)
	}
	if strings.ContainsAny(value, "?#") {
		return Repository{}, "", contextSourceErrorf("context source must not contain a query or fragment")
	}
	if filepath.IsAbs(value) || strings.HasPrefix(value, "/") ||
		strings.HasPrefix(value, "~/") || strings.HasPrefix(value, "./") ||
		strings.HasPrefix(value, "../") || (len(value) > 1 && value[1] == ':') {
		return Repository{}, "", contextSourceErrorf("context source %q must not be a local or absolute path", value)
	}
	if strings.Contains(value, "://") {
		return parseURLCoordinate(value)
	}
	if strings.Contains(value, "@") && strings.Contains(value, ":") {
		return parseSCPCoordinate(value)
	}
	return parseShortCoordinate(value)
}

func parseShortCoordinate(value string) (Repository, string, error) {
	parts := strings.Split(value, "/")
	if len(parts) < 2 {
		return Repository{}, "", contextSourceErrorf("context source %q must use owner/repository form", value)
	}

	repoParts := 2
	hostQualified := isHostName(parts[0]) && (len(parts) >= 3 || parts[0] == "github.com" || parts[0] == "www.github.com" || parts[0] == "localhost")
	var repoValue string
	if hostQualified {
		if len(parts) < 3 {
			return Repository{}, "", contextSourceErrorf("context source %q must name a host, owner, and repository", value)
		}
		repoParts = 3
		// Going through the URL parser preserves non-GitHub hosts. The
		// workflow repository's shorthand parser is intentionally GitHub-only.
		repoValue = "https://" + strings.Join(parts[:repoParts], "/")
	} else {
		repoValue = strings.Join(parts[:repoParts], "/")
	}
	for _, part := range parts[:repoParts] {
		if !validRepositoryPart(part) {
			return Repository{}, "", contextSourceErrorf("context source %q contains an unsafe repository component", value)
		}
	}
	repo, err := workflowrepo.ParseRepository(repoValue)
	if err != nil {
		return Repository{}, "", contextSourceErrorf("invalid context source %q: %w", value, err)
	}

	path := ""
	if len(parts) > repoParts {
		path, err = cleanSourcePath(strings.Join(parts[repoParts:], "/"))
		if err != nil {
			return Repository{}, "", contextSourceErrorf("unsafe context source path in %q: %w", value, err)
		}
	}
	return repo, path, nil
}

func parseSCPCoordinate(value string) (Repository, string, error) {
	at := strings.Index(value, "@")
	colon := strings.Index(value, ":")
	if at <= 0 || colon <= at || value[:at] != "git" {
		return Repository{}, "", contextSourceErrorf("context source must not contain credentials")
	}
	host := value[at+1 : colon]
	if host == "" || strings.ContainsAny(host, `/\\@?:#%`) {
		return Repository{}, "", contextSourceErrorf("context source %q has an unsafe Git host", value)
	}
	parts := strings.Split(value[colon+1:], "/")
	if len(parts) < 2 {
		return Repository{}, "", contextSourceErrorf("context source %q must use git@host:owner/repository form", value)
	}
	for _, part := range parts[:2] {
		if !validRepositoryPart(part) {
			return Repository{}, "", contextSourceErrorf("context source %q contains an unsafe repository component", value)
		}
	}
	repoValue := "git@" + host + ":" + strings.Join(parts[:2], "/")
	repo, err := workflowrepo.ParseRepository(repoValue)
	if err != nil {
		return Repository{}, "", contextSourceErrorf("invalid context source %q: %w", value, err)
	}
	path := ""
	if len(parts) > 2 {
		path, err = cleanSourcePath(strings.Join(parts[2:], "/"))
		if err != nil {
			return Repository{}, "", contextSourceErrorf("unsafe context source path in %q: %w", value, err)
		}
	}
	return repo, path, nil
}

func parseURLCoordinate(value string) (Repository, string, error) {
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || !strings.HasPrefix(u.Path, "/") {
		return Repository{}, "", contextSourceErrorf("invalid context source URL %q", value)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "ssh" {
		return Repository{}, "", contextSourceErrorf("context source %q must use HTTPS or SSH", value)
	}
	if u.User != nil {
		_, hasPassword := u.User.Password()
		if scheme != "ssh" || u.User.Username() != "git" || hasPassword {
			return Repository{}, "", contextSourceErrorf("context source must not contain credentials")
		}
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return Repository{}, "", contextSourceErrorf("context source must not contain a query or fragment")
	}
	if strings.ContainsAny(u.Host, `/\\`) || strings.Contains(u.Host, "@") {
		return Repository{}, "", contextSourceErrorf("context source %q has an unsafe Git host", value)
	}
	escapedPath := strings.ToLower(u.EscapedPath())
	if strings.Contains(escapedPath, "%2f") || strings.Contains(escapedPath, "%5c") || strings.Contains(escapedPath, "%00") {
		return Repository{}, "", contextSourceErrorf("context source %q contains an encoded path escape", value)
	}

	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) < 2 {
		return Repository{}, "", contextSourceErrorf("context source %q must name an owner and repository", value)
	}
	for _, part := range parts[:2] {
		if !validRepositoryPart(part) {
			return Repository{}, "", contextSourceErrorf("context source %q contains an unsafe repository component", value)
		}
	}
	repoValue := *u
	repoValue.Path = "/" + strings.Join(parts[:2], "/")
	repoValue.RawPath = ""
	repoValue.RawQuery = ""
	repoValue.ForceQuery = false
	repoValue.Fragment = ""
	repo, err := workflowrepo.ParseRepository(repoValue.String())
	if err != nil {
		return Repository{}, "", contextSourceErrorf("invalid context source %q: %w", value, err)
	}

	path := ""
	if len(parts) > 2 {
		path, err = cleanSourcePath(strings.Join(parts[2:], "/"))
		if err != nil {
			return Repository{}, "", contextSourceErrorf("unsafe context source path in %q: %w", value, err)
		}
	}
	return repo, path, nil
}

func cleanSourcePath(value string) (string, error) {
	if strings.Contains(value, "%") {
		return "", contextSourceErrorf("encoded path components are not allowed")
	}
	if strings.ContainsAny(value, "?#") {
		return "", contextSourceErrorf("query and fragment components are not allowed")
	}
	for _, part := range strings.Split(value, "/") {
		if len(part) > 1 && part[1] == ':' {
			return "", contextSourceErrorf("drive-qualified path components are not allowed")
		}
		if strings.EqualFold(part, ".git") {
			return "", contextSourceErrorf("Git metadata path components are not allowed")
		}
	}
	return workflowrepo.CleanPath(value)
}

func validRepositoryPart(part string) bool {
	if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") || strings.ContainsAny(part, `:(@?#%`) {
		return false
	}
	return !strings.ContainsFunc(part, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	})
}

func isHostName(value string) bool {
	return value == "github.com" || value == "www.github.com" || value == "localhost" || strings.Contains(value, ".")
}
