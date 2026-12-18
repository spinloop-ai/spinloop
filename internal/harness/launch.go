package harness

import (
	"context"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// LaunchArgser is a Harness whose launch command takes arguments of its own
// ahead of the ones a launch forwards. A harness without the method is
// launched with the forwarded arguments unchanged.
type LaunchArgser interface {
	// LaunchArgs returns the arguments to run bin with, given the arguments
	// the launch forwards.
	LaunchArgs(bin string, forwarded []string) []string
}

// opencodeStandaloneFlag makes opencode run a private server inside the
// launched process instead of attaching to its shared background service.
// opencode substitutes {env:VAR} references in its config in the environment
// of the process running the server. The background service runs with its
// own environment, which does not hold the keys spinloop passes to the
// process it launches; a private server runs with that environment.
const opencodeStandaloneFlag = "--standalone"

// opencodeMinStandaloneMajor is the first opencode major version with a
// background service, and so with --standalone.
const opencodeMinStandaloneMajor = 2

// opencodeVersion runs bin --version and returns its output, or "" when it
// cannot be run within the timeout. A variable so tests can stub it.
var opencodeVersion = func(bin string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return ""
	}
	return string(out)
}

var versionMajor = regexp.MustCompile(`v?(\d+)\.\d+`)

// LaunchArgs puts --standalone ahead of the forwarded arguments, so the
// {env:} key references in the config resolve in the launched process. The
// forwarded arguments are returned unchanged when they already choose a
// server (--standalone or --server), or when bin's version is not one that
// has the flag: older than 2, or unreadable.
func (opencodeHarness) LaunchArgs(bin string, forwarded []string) []string {
	for _, a := range forwarded {
		if a == opencodeStandaloneFlag || a == "--server" || strings.HasPrefix(a, "--server=") {
			return forwarded
		}
	}
	m := versionMajor.FindStringSubmatch(opencodeVersion(bin))
	if m == nil {
		return forwarded
	}
	if major, err := strconv.Atoi(m[1]); err != nil || major < opencodeMinStandaloneMajor {
		return forwarded
	}
	return append([]string{opencodeStandaloneFlag}, forwarded...)
}
