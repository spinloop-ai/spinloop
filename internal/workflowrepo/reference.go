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
	if isHostName(parts[0]) && len(parts) >= 4 {
		repo, err := ParseRepository(strings.Join(parts[:3], "/"))
		if err != nil {
			return Reference{}, err
		}
		return makeReference(repo, strings.Join(parts[3:], "/"))
	}
	if len(parts) < 3 {
		return Reference{}, fmt.Errorf("workflow ID %q must name a repository and path", value)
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
				return Reference{}, fmt.Errorf("workflow ID %q names a different repository from --repo %q", arg, repo)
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
	if strings.ContainsAny(value, "?#") {
		return "<invalid>"
	}
	if strings.Contains(value, "://") {
		if u, err := url.Parse(value); err == nil && u.User != nil {
			return "<invalid>"
		}
		return value
	}
	if at := strings.Index(value, "@"); at > 0 && value[:at] != "git" {
		return "<invalid>"
	}
	return value
}

// IsQualified reports whether a factory workflow value has the repository/path
// form rather than being a local workflows.yaml name. Malformed qualified
// values still return true so the resolver can report the fault.
func IsQualified(value string) bool {
	if isFullGitReference(value) {
		return true
	}
	parts := strings.Split(value, "/")
	if isHostName(parts[0]) {
		return len(parts) >= 4
	}
	return len(parts) >= 3
}

// CleanPath validates a relative workflow directory path.
func CleanPath(value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("workflow path cannot be empty")
	}
	if strings.IndexByte(value, 0) >= 0 || strings.Contains(value, `\`) || filepath.IsAbs(value) || strings.HasPrefix(value, "/") || (len(value) > 1 && value[1] == ':') {
		return "", fmt.Errorf("workflow path %q must be a relative, clean directory path", value)
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("workflow path %q must be a relative, clean directory path", value)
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
	return value == "github.com" || value == "www.github.com" || strings.Contains(value, ".")
}

func isLocalRepository(value string) bool {
	return filepath.IsAbs(value) || strings.HasPrefix(value, "file://") || strings.HasPrefix(value, "./") || strings.HasPrefix(value, "../") || strings.HasPrefix(value, "~/")
}

func localRepository(value string) (Repository, error) {
	source := value
	canonical := value
	if strings.HasPrefix(value, "file://") {
		u, err := url.Parse(value)
		if err != nil || u.Path == "" {
			return Repository{}, fmt.Errorf("invalid local repository %q", value)
		}
		canonical = "file://" + filepath.ToSlash(filepath.Clean(u.Path))
	} else {
		if strings.HasPrefix(value, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return Repository{}, fmt.Errorf("resolving local repository %q: %w", value, err)
			}
			source = filepath.Join(home, value[2:])
		}
		absolute, err := filepath.Abs(source)
		if err != nil {
			return Repository{}, fmt.Errorf("resolving local repository %q: %w", value, err)
		}
		source = absolute
		canonical = absolute
	}
	return Repository{Canonical: canonical, Display: value, Source: source}, nil
}

func parseSCPRepository(value string, withPath bool) (Reference, error) {
	at := strings.Index(value, "@")
	colon := strings.Index(value, ":")
	if at <= 0 || colon <= at || value[:at] != "git" {
		return Reference{}, fmt.Errorf("repository reference must not contain credentials")
	}
	prefix := value[:colon+1]
	parts := strings.Split(value[colon+1:], "/")
	need := 2
	if withPath {
		need = 3
	}
	if len(parts) < need || parts[0] == "" || parts[1] == "" {
		return Reference{}, fmt.Errorf("invalid Git repository reference %q", value)
	}
	repoValue := prefix + strings.Join(parts[:2], "/")
	repo, err := parseSCPRepositoryOnly(repoValue)
	if err != nil {
		return Reference{}, err
	}
	if !withPath {
		return Reference{Repo: repo}, nil
	}
	return makeReference(repo, strings.Join(parts[2:], "/"))
}

func parseSCPRepositoryOnly(value string) (Repository, error) {
	at := strings.Index(value, "@")
	colon := strings.Index(value, ":")
	if at <= 0 || colon <= at || value[:at] != "git" {
		return Repository{}, fmt.Errorf("repository reference must not contain credentials")
	}
	if colon < 0 {
		return Repository{}, fmt.Errorf("invalid Git repository")
	}
	prefix := value[:colon+1]
	parts := strings.Split(value[colon+1:], "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return Repository{}, fmt.Errorf("invalid Git repository %q", value)
	}
	repoName := strings.TrimSuffix(parts[1], ".git")
	if repoName == "" {
		return Repository{}, fmt.Errorf("invalid Git repository %q", value)
	}
	display := prefix + parts[0] + "/" + repoName
	canonical := display
	source := display
	if strings.HasPrefix(display, "git@github.com:") || strings.HasPrefix(display, "git@www.github.com:") {
		canonical = "github.com/" + parts[0] + "/" + repoName
	}
	return Repository{Canonical: canonical, Display: display, Source: source}, nil
}

func parseURLRepository(value string, withPath bool) (Reference, error) {
	u, err := url.Parse(value)
	if err != nil || u.Host == "" {
		return Reference{}, fmt.Errorf("invalid Git repository URL")
	}
	if u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || strings.ContainsAny(u.Path, "?#") {
		return Reference{}, fmt.Errorf("repository URL must not contain query or fragment components")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return Reference{}, fmt.Errorf("invalid Git repository URL")
	}
	if withPath && len(parts) < 3 {
		return Reference{}, fmt.Errorf("workflow ID must name a repository and path")
	}
	repoValue := *u
	repoValue.Path = "/" + strings.Join(parts[:2], "/")
	repoValue.RawQuery = ""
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
		if hasPassword || u.Scheme != "ssh" || u.User.Username() != "git" {
			return Repository{}, fmt.Errorf("repository URL must not contain credentials")
		}
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 {
		return Repository{}, fmt.Errorf("invalid Git repository URL")
	}
	repoName := strings.TrimSuffix(parts[1], ".git")
	if repoName == "" {
		return Repository{}, fmt.Errorf("invalid Git repository URL")
	}
	u.Path = "/" + parts[0] + "/" + repoName
	display := u.String()
	canonical := display
	source := display
	if strings.EqualFold(u.Hostname(), "github.com") || strings.EqualFold(u.Hostname(), "www.github.com") {
		canonical = "github.com/" + parts[0] + "/" + repoName
		display = parts[0] + "/" + repoName
		if u.Scheme == "ssh" {
			display = u.String()
		}
		if u.Scheme != "ssh" {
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
	if isHostName(parts[0]) && (len(parts) >= 3 || parts[0] == "github.com" || parts[0] == "www.github.com") {
		if len(parts) != 3 {
			return Repository{}, fmt.Errorf("repository %q must name a host, owner, and repository", value)
		}
		value = strings.Join(parts[1:], "/")
		parts = parts[1:]
	}
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return Repository{}, fmt.Errorf("repository %q must use owner/repository form", value)
	}
	repoName := strings.TrimSuffix(parts[1], ".git")
	if repoName == "" {
		return Repository{}, fmt.Errorf("repository %q must use owner/repository form", value)
	}
	display := parts[0] + "/" + repoName
	return Repository{
		Canonical: "github.com/" + display,
		Display:   display,
		Source:    "https://github.com/" + display + ".git",
	}, nil
}
