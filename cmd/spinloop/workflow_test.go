package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

func TestWorkflowCommands(t *testing.T) {
	t.Setenv("SPINLOOP_CONFIG_DIR", t.TempDir())
	repo := makeCLIWorkflowRepo(t)

	out := captureStdout(t, func() {
		if err := cmdWorkflow([]string{"ls", "--repo", repo}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "bare\tavailable") || !strings.Contains(out, "design-build-review\tavailable") {
		t.Fatalf("ls did not list available workflows:\n%s", out)
	}

	var pullOut string
	errOut := captureStderr(t, func() {
		pullOut = captureStdout(t, func() {
			if err := cmdWorkflow([]string{"pull", "bare", "--repo", repo}); err != nil {
				t.Fatal(err)
			}
		})
	})
	if !strings.Contains(pullOut, "pulled ") || !strings.Contains(pullOut, "bare") {
		t.Fatalf("pull did not report its result: %q", pullOut)
	}
	if !strings.Contains(errOut, "pulling ") {
		t.Fatalf("pull did not report progress on stderr: %q", errOut)
	}

	showOut := captureStdout(t, func() {
		if err := cmdWorkflow([]string{"show", "bare", "--repo", repo}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(showOut, "name: bare") || !strings.Contains(showOut, "steps:") {
		t.Fatalf("show did not print the definition:\n%s", showOut)
	}

	removeOut := captureStdout(t, func() {
		if err := cmdWorkflow([]string{"rm", "bare", "--repo", repo}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(removeOut, "removed ") {
		t.Fatalf("rm did not report its result: %q", removeOut)
	}
	out = captureStdout(t, func() {
		if err := cmdWorkflow([]string{"ls", "--repo", repo}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "bare\tavailable") {
		t.Fatalf("rm did not make the workflow available again:\n%s", out)
	}
}

func TestWorkflowRootDispatchAndRepoFlags(t *testing.T) {
	t.Setenv("SPINLOOP_CONFIG_DIR", t.TempDir())
	repo := makeCLIWorkflowRepo(t)
	out, err := rootExec(t, "workflow", "ls", "--repo", repo)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "bare") {
		t.Fatalf("root workflow dispatch did not list workflows:\n%s", out)
	}

	group := workflowCmd()
	for _, sub := range group.Commands() {
		flag := sub.Flags().Lookup("repo")
		if flag == nil {
			t.Errorf("workflow %s has no --repo flag", sub.Name())
		} else if flag.DefValue != workflowrepo.DefaultRepo {
			t.Errorf("workflow %s --repo default = %q", sub.Name(), flag.DefValue)
		}
	}
}

func TestWorkflowCompletionIsOfflineAndSilent(t *testing.T) {
	t.Setenv("SPINLOOP_CONFIG_DIR", t.TempDir())
	got, directive := complete(t, "workflow", "")
	if !hasAll(got, "ls", "pull", "rm", "show") {
		t.Fatalf("workflow subcommands missing from completion: %v", got)
	}
	if directive != directiveNoFile {
		t.Fatalf("workflow group directive = %q", directive)
	}
	got, directive = completeQuiet(t, "workflow", "show", "")
	if len(got) != 0 || directive != directiveNoFile {
		t.Fatalf("workflow show completion = %v, %q", got, directive)
	}
	_, _ = completeQuiet(t, "workflow", "show", "--repo", "")
}

func TestWorkflowArgumentErrors(t *testing.T) {
	t.Setenv("SPINLOOP_CONFIG_DIR", t.TempDir())
	if err := cmdWorkflow([]string{"pull"}); err == nil {
		t.Fatal("pull without a workflow succeeded")
	}
	repo := makeCLIWorkflowRepo(t)
	if err := cmdWorkflow([]string{"rm", "missing", "--repo", repo}); err == nil || !strings.Contains(err.Error(), "not cached") {
		t.Fatalf("rm of an uncached workflow should fail clearly, got %v", err)
	}
}

func makeCLIWorkflowRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	workflowTestGit(t, "", "init", "-q", dir)
	workflowTestGit(t, dir, "config", "user.email", "workflows@example.invalid")
	workflowTestGit(t, dir, "config", "user.name", "Workflow Test")
	workflowTestWrite(t, filepath.Join(dir, "bare", "workflow.yaml"), "name: bare\nsteps:\n  - name: run\n    instructions: do the work\n")
	workflowTestWrite(t, filepath.Join(dir, "design-build-review", "workflow.yaml"), "name: design-build-review\nsteps:\n  - name: design\n    instructions: design it\n  - name: implement\n    instructions: implement it\n  - name: review\n    instructions: review it\n")
	workflowTestWrite(t, filepath.Join(dir, "design-build-review", "README.md"), "associated files")
	workflowTestGit(t, dir, "add", ".")
	workflowTestGit(t, dir, "commit", "-q", "-m", "workflows")
	return dir
}

func workflowTestWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func workflowTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}
