// Package workflowrepo resolves repository-backed workflow references and
// manages their machine-local cache.
package workflowrepo

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// DefaultRepo is the official workflow repository used when --repo is absent.
const DefaultRepo = "github.com/spinloop-ai/spinloop-workflows"

// Repository identifies a Git repository. Canonical is the cache identity,
// Display is the form used in workflow IDs, and Source is passed to git clone.
type Repository struct {
	Canonical string
	Display   string
	Source    string
}

// Reference identifies one workflow directory within a repository.
type Reference struct {
	Repo Repository
	Path string
}

// ID returns the repository/path form of the reference.
func (r Reference) ID() string {
	return strings.TrimSuffix(r.Repo.Display, "/") + "/" + r.Path
}

// ParseRepository parses a --repo value. GitHub owner/repository shorthand,
// GitHub host shorthand, SSH, HTTPS, file URLs, and local paths are accepted.
func ParseRepository(value string) (Repository, error) {
	if value == "" {
		return Repository{}, fmt.Errorf("repository cannot be empty")
	}
	if strings.ContainsAny(value, "?#") {
		return Repository{}, fmt.Errorf("repository reference must not contain query or fragment components")
	}
	if isLocalRepository(value) {
		return localRepository(value)
	}
	if isSCPRepository(value) {
		ref, err := parseSCPRepository(value, false)
		if err != nil {
			return Repository{}, err
		}
		return ref.Repo, nil
	}
	if strings.Contains(value, "://") {
		ref, err := parseURLRepository(value, false)
		if err != nil {
			return Repository{}, err
		}
		return ref.Repo, nil
	}
	return parseShortRepository(value)
}

// ParseID parses a fully qualified repository/path workflow ID.
func ParseID(value string) (Reference, error) {
	if value == "" {
		return Reference{}, fmt.Errorf("workflow ID cannot be empty")
	}
	if strings.ContainsAny(value, "?#") {
		return Reference{}, fmt.Errorf("workflow ID must not contain query or fragment components")
	}
	if isSCPRepository(value) {
		return parseSCPRepository(value, true)
	}
	if strings.Contains(value, "://") {
		return parseURLReference(value)
	}
	parts := strings.Split(value, "/")
	if isHostName(parts[0]) {
		if len(parts) < 4 {
			return Reference{}, fmt.Errorf("workflow ID %q must name a repository and path", SafeReferenceForError(value))
		}
		repo, err := ParseRepository(strings.Join(parts[:3], "/"))
		if err != nil {
			return Reference{}, err
		}
		return makeReference(repo, strings.Join(parts[3:], "/"))
	}
	if len(parts) < 3 {
		return Reference{}, fmt.Errorf("workflow ID %q must name a repository and path", SafeReferenceForError(value))
	}
	repo, err := ParseRepository(strings.Join(parts[:2], "/"))
	if err != nil {
		return Reference{}, err
	}
	return makeReference(repo, strings.Join(parts[2:], "/"))
}

// ParseReference parses a CLI workflow argument. repoSet records whether the
// operator explicitly supplied --repo; an explicit repo makes the argument a
// path unless it is itself a full Git URL.
func ParseReference(arg, repo string, repoSet bool) (Reference, error) {
	if arg == "" {
		return Reference{}, fmt.Errorf("workflow cannot be empty")
	}
	if isFullGitReference(arg) {
		ref, err := ParseID(arg)
		if err != nil {
			return Reference{}, err
		}
		if repoSet {
			selected, err := ParseRepository(repo)
			if err != nil {
				return Reference{}, err
			}
			if selected.Canonical != ref.Repo.Canonical {
				return Reference{}, fmt.Errorf("workflow ID %q names a different repository from --repo %q", SafeReferenceForError(arg), SafeReferenceForError(repo))
			}
		}
		return ref, nil
	}
	if repoSet {
		selected, err := ParseRepository(repo)
		if err != nil {
			return Reference{}, err
		}
		path, err := CleanPath(arg)
		if err != nil {
			return Reference{}, err
		}
		return Reference{Repo: selected, Path: path}, nil
	}
	if IsQualified(arg) {
		return ParseID(arg)
	}
	selected, err := ParseRepository(DefaultRepo)
	if err != nil {
		return Reference{}, err
	}
	path, err := CleanPath(arg)
	if err != nil {
		return Reference{}, err
	}
	return Reference{Repo: selected, Path: path}, nil
}

// SafeReferenceForError returns a diagnostic label without echoing
// credential-bearing or query/fragment coordinates.
func SafeReferenceForError(value string) string {
	if value == "" {
		return value
	}
	// Query, fragment, userinfo and malformed URL material are never useful in
	// a diagnostic. In particular, url.Parse errors often quote the complete
	// input, including credentials, so malformed URLs are redacted wholesale.
	if strings.ContainsAny(value, "?#") || strings.Contains(value, "%") || strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return "<invalid>"
	}
	if strings.Contains(value, "://") {
		u, err := url.Parse(value)
		if err != nil || u.User != nil || strings.ContainsAny(u.Path, "@:") {
			return "<invalid>"
		}
		return value
	}
	// SCP and other credential-like coordinates are not safe to echo, even
	// when they are malformed. Ordinary owner/repository and local names do
	// not contain these characters.
	if strings.ContainsAny(value, "@:") {
		return "<invalid>"
	}
	return value
}

// IsQualified reports whether a factory workflow value has the repository/path
// form rather than being a local workflows.yaml name. Malformed qualified
// values still return true so the resolver can report the fault.
func IsQualified(value string) bool {
	// A query or fragment makes even a two-component local-looking value an
	// invalid repository coordinate, not a safe local workflow name.
	if strings.ContainsAny(value, "?#") {
		return true
	}
	if isFullGitReference(value) {
		return true
	}
	parts := strings.Split(value, "/")
	if isHostName(parts[0]) {
		return len(parts) >= 3
	}
	return len(parts) >= 3
}

// CleanPath validates a relative workflow directory path.
func CleanPath(value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("workflow path cannot be empty")
	}
	if strings.IndexByte(value, 0) >= 0 || strings.ContainsAny(value, "?#@:%\\") || strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 || filepath.IsAbs(value) || strings.HasPrefix(value, "/") || (len(value) > 1 && value[1] == ':') {
		return "", fmt.Errorf("workflow path %q must be a relative, clean directory path", SafeReferenceForError(value))
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("workflow path %q must be a relative, clean directory path", SafeReferenceForError(value))
		}
	}
	return value, nil
}

func makeReference(repo Repository, path string) (Reference, error) {
	clean, err := CleanPath(path)
	if err != nil {
		return Reference{}, err
	}
	return Reference{Repo: repo, Path: clean}, nil
}

func isFullGitReference(value string) bool {
	return isSCPRepository(value) || strings.Contains(value, "://")
}

func isSCPRepository(value string) bool {
	if strings.Contains(value, "://") {
		return false
	}
	at := strings.Index(value, "@")
	return at > 0 && strings.Contains(value[at+1:], ":")
}

func isHostName(value string) bool {
	return value == "github.com" || value == "www.github.com" || value == "localhost" || strings.Contains(value, ".")
}

func canonicalGitHost(value string) string {
	host := strings.ToLower(strings.TrimSuffix(value, "."))
	if host == "www.github.com" {
		return "github.com"
	}
	return host
}

func isGitHubHost(value string) bool {
	host := canonicalGitHost(value)
	return host == "github.com"
}

func validGitHost(value string) bool {
	if value == "" || strings.ContainsAny(value, `/\\@?:#%`) {
		return false
	}
	return !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	})
}

func validRepositoryComponent(value string) bool {
	if value == "" || value == "." || value == ".." || strings.EqualFold(value, ".git") || strings.ContainsAny(value, `:(@?#%\\`) {
		return false
	}
	return !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	})
}

func isLocalRepository(value string) bool {
	return filepath.IsAbs(value) || strings.HasPrefix(value, "file://") || strings.HasPrefix(value, "./") || strings.HasPrefix(value, "../") || strings.HasPrefix(value, "~/")
}

func localRepository(value string) (Repository, error) {
	source := value
	canonical := value
	if strings.HasPrefix(value, "file://") {
		u, err := url.Parse(value)
		if err != nil || u.Path == "" || u.User != nil || u.Host != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return Repository{}, fmt.Errorf("invalid local repository %q", SafeReferenceForError(value))
		}
		canonical = "file://" + filepath.ToSlash(filepath.Clean(u.Path))
	} else {
		if strings.HasPrefix(value, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return Repository{}, fmt.Errorf("resolving local repository %q: %w", SafeReferenceForError(value), err)
			}
			source = filepath.Join(home, value[2:])
		}
		absolute, err := filepath.Abs(source)
		if err != nil {
			return Repository{}, fmt.Errorf("resolving local repository %q: %w", SafeReferenceForError(value), err)
		}
		source = absolute
		canonical = absolute
	}
	return Repository{Canonical: canonical, Display: value, Source: source}, nil
}

func parseSCPRepository(value string, withPath bool) (Reference, error) {
	// SCP coordinates have exactly one git user, one host and one colon. Do
	// not let a second userinfo-like component or an empty host slip through.
	if strings.Count(value, "@") != 1 || strings.Count(value, ":") != 1 {
		return Reference{}, fmt.Errorf("invalid Git repository reference")
	}
	at := strings.Index(value, "@")
	colon := strings.Index(value, ":")
	if at <= 0 || colon <= at || value[:at] != "git" {
		return Reference{}, fmt.Errorf("repository reference must not contain credentials")
	}
	host := value[at+1 : colon]
	if !validGitHost(host) {
		return Reference{}, fmt.Errorf("invalid Git repository host")
	}
	parts := strings.Split(value[colon+1:], "/")
	if (!withPath && len(parts) != 2) || (withPath && len(parts) < 3) {
		return Reference{}, fmt.Errorf("invalid Git repository reference")
	}
	if !validRepositoryComponent(parts[0]) {
		return Reference{}, fmt.Errorf("invalid Git repository owner")
	}
	repoName := strings.TrimSuffix(parts[1], ".git")
	if !validRepositoryComponent(repoName) {
		return Reference{}, fmt.Errorf("invalid Git repository name")
	}
	display := "git@" + host + ":" + parts[0] + "/" + repoName
	canonical := canonicalGitHost(host) + "/" + parts[0] + "/" + repoName
	repo := Repository{Canonical: canonical, Display: display, Source: display}
	if !withPath {
		return Reference{Repo: repo}, nil
	}
	return makeReference(repo, strings.Join(parts[2:], "/"))
}

func parseURLRepository(value string, withPath bool) (Reference, error) {
	u, err := url.Parse(value)
	if err != nil || u.Host == "" {
		return Reference{}, fmt.Errorf("invalid Git repository URL")
	}
	if strings.EqualFold(u.Scheme, "file") {
		return Reference{}, fmt.Errorf("file repository URLs are not valid workflow references")
	}
	if u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || strings.ContainsAny(u.Path, "?#") {
		return Reference{}, fmt.Errorf("repository URL must not contain query or fragment components")
	}
	escapedPath := strings.ToLower(u.EscapedPath())
	if strings.Contains(escapedPath, "%2f") || strings.Contains(escapedPath, "%5c") || strings.Contains(escapedPath, "%00") {
		return Reference{}, fmt.Errorf("repository URL contains an encoded path escape")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || !validRepositoryComponent(parts[0]) || !validRepositoryComponent(strings.TrimSuffix(parts[1], ".git")) {
		return Reference{}, fmt.Errorf("invalid Git repository URL")
	}
	if withPath && len(parts) < 3 {
		return Reference{}, fmt.Errorf("workflow ID must name a repository and path")
	}
	repoValue := *u
	repoValue.Path = "/" + strings.Join(parts[:2], "/")
	repoValue.RawPath = ""
	repoValue.RawQuery = ""
	repoValue.ForceQuery = false
	repoValue.Fragment = ""
	repo, err := repositoryFromURL(repoValue)
	if err != nil {
		return Reference{}, err
	}
	if !withPath {
		return Reference{Repo: repo}, nil
	}
	return makeReference(repo, strings.Join(parts[2:], "/"))
}

func parseURLReference(value string) (Reference, error) {
	return parseURLRepository(value, true)
}

func repositoryFromURL(u url.URL) (Repository, error) {
	if u.User != nil {
		_, hasPassword := u.User.Password()
		if hasPassword || !strings.EqualFold(u.Scheme, "ssh") || u.User.Username() != "git" {
			return Repository{}, fmt.Errorf("repository URL must not contain credentials")
		}
	}
	if !validGitHost(u.Hostname()) {
		return Repository{}, fmt.Errorf("invalid Git repository host")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 || !validRepositoryComponent(parts[0]) {
		return Repository{}, fmt.Errorf("invalid Git repository URL")
	}
	repoName := strings.TrimSuffix(parts[1], ".git")
	if !validRepositoryComponent(repoName) {
		return Repository{}, fmt.Errorf("invalid Git repository URL")
	}
	u.Path = "/" + parts[0] + "/" + repoName
	u.RawPath = ""
	display := u.String()
	hostname := canonicalGitHost(u.Hostname())
	host := hostname
	if port := u.Port(); port != "" {
		host += ":" + port
	}
	canonical := host + "/" + parts[0] + "/" + repoName
	source := display
	if isGitHubHost(hostname) && u.Port() == "" {
		canonical = "github.com/" + parts[0] + "/" + repoName
		display = parts[0] + "/" + repoName
		if strings.EqualFold(u.Scheme, "ssh") {
			display = u.String()
		} else {
			source = "https://github.com/" + parts[0] + "/" + repoName + ".git"
		}
	}
	return Repository{Canonical: canonical, Display: display, Source: source}, nil
}

func parseShortRepository(value string) (Repository, error) {
	if strings.ContainsAny(value, "@:") {
		return Repository{}, fmt.Errorf("repository reference must not contain credentials")
	}
	parts := strings.Split(value, "/")
	host := ""
	if isHostName(parts[0]) && (len(parts) >= 3 || parts[0] == "github.com" || parts[0] == "www.github.com" || parts[0] == "localhost") {
		if len(parts) != 3 {
			return Repository{}, fmt.Errorf("repository %q must name a host, owner, and repository", SafeReferenceForError(value))
		}
		host = parts[0]
		parts = parts[1:]
	}
	if len(parts) != 2 || !validRepositoryComponent(parts[0]) || !validRepositoryComponent(strings.TrimSuffix(parts[1], ".git")) || strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return Repository{}, fmt.Errorf("repository %q must use owner/repository form", SafeReferenceForError(value))
	}
	repoName := strings.TrimSuffix(parts[1], ".git")
	display := parts[0] + "/" + repoName
	canonicalHost := "github.com"
	sourceHost := "github.com"
	if host != "" {
		canonicalHost = canonicalGitHost(host)
		sourceHost = canonicalHost
		if !isGitHubHost(host) {
			// Keep a non-GitHub host in the display identity. Rewriting it to
			// GitHub would resolve a different repository and break alias matching.
			display = canonicalHost + "/" + display
		}
	}
	return Repository{
		Canonical: canonicalHost + "/" + parts[0] + "/" + repoName,
		Display:   display,
		Source:    "https://" + sourceHost + "/" + parts[0] + "/" + repoName + ".git",
	}, nil
}
