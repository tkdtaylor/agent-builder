package publisher_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tkdtaylor/agent-builder/internal/publisher"
)

func TestPublishUsesRequestWorktreeDisablesHooksAndScrubsEnv_TC_186_05(t *testing.T) {
	// TC-186-05: Publish runs in request.Worktree (dirB, not config Worktree dirA),
	// disables .git/hooks via -c core.hooksPath=/dev/null, and scrubs unrelated
	// host secrets from subprocess environments.
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("TC-186-05 real git binary required on PATH: %v", err)
	}

	bareRemote := filepath.Join(t.TempDir(), "remote.git")
	tc186RunGit(t, "", gitPath, "init", "--bare", bareRemote)

	dirA := filepath.Join(t.TempDir(), "dirA")
	tc186InitBranchCommit(t, gitPath, dirA, bareRemote, "task/186-ok", "a.txt", "commit from dirA\n")
	shaA := tc186RevParse(t, gitPath, dirA, "HEAD")

	dirB := filepath.Join(t.TempDir(), "dirB")
	tc186InitBranchCommit(t, gitPath, dirB, bareRemote, "task/186-ok", "b.txt", "commit from dirB\n")
	shaB := tc186RevParse(t, gitPath, dirB, "HEAD")
	if shaA == shaB {
		t.Fatalf("TC-186-05 dirA and dirB unexpectedly produced identical commit %q", shaA)
	}

	pwnedMarker := filepath.Join(t.TempDir(), "pwned")
	hookPath := filepath.Join(dirB, ".git", "hooks", "pre-push")
	if err := os.MkdirAll(filepath.Dir(hookPath), 0o755); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}
	hookScript := "#!/bin/sh\nprintf 'pwned\\n' > " + tc186PubShellQuote(pwnedMarker) + "\nexit 1\n"
	if err := os.WriteFile(hookPath, []byte(hookScript), 0o755); err != nil {
		t.Fatalf("write pre-push hook: %v", err)
	}

	t.Setenv("ANTHROPIC_API_KEY", "secret-anthropic-186")
	t.Setenv("AGENT_BUILDER_TELEGRAM_BOT_TOKEN", "secret-telegram-186")
	t.Setenv("OPENAI_API_KEY", "secret-openai-186")

	ghEnvFile := filepath.Join(t.TempDir(), "gh-env.txt")
	ghCwdFile := filepath.Join(t.TempDir(), "gh-cwd.txt")
	ghShim := tc186WriteShim(t, t.TempDir(), "gh", fmt.Sprintf(`#!/bin/sh
set -eu
pwd > %s
env > %s
if [ "$1" = "pr" ] && [ "$2" = "view" ]; then
	exit 1
fi
printf 'https://github.com/example/repo/pull/186\n'
`, tc186PubShellQuote(ghCwdFile), tc186PubShellQuote(ghEnvFile)))

	pub := publisher.NewGitHubCLI(publisher.GitHubCLIConfig{
		GitPath:  gitPath,
		GHPath:   ghShim,
		Worktree: dirA,
		Remote:   bareRemote,
	})

	res, err := pub.Publish(context.Background(), publisher.Request{
		Worktree: dirB,
		Remote:   bareRemote,
		Branch:   "task/186-ok",
	})
	if err != nil {
		t.Fatalf("TC-186-05 Publish() error = %v, want nil", err)
	}
	if res.PRURL != "https://github.com/example/repo/pull/186" || res.PRID != "186" {
		t.Fatalf("TC-186-05 Result = %+v, want PRURL and PRID 186", res)
	}

	if _, statErr := os.Stat(pwnedMarker); !os.IsNotExist(statErr) {
		t.Fatalf("TC-186-05 untrusted .git/hooks/pre-push executed on host (stat err = %v)", statErr)
	}

	pushedSHA := tc186RevParseBare(t, gitPath, bareRemote, "refs/heads/task/186-ok")
	if pushedSHA != shaB {
		t.Fatalf("TC-186-05 remote refs/heads/task/186-ok = %q, want dirB commit %q (dirA was %q)", pushedSHA, shaB, shaA)
	}

	gotGHCwd := strings.TrimSpace(tc186ReadText(t, ghCwdFile))
	realDirB, err := filepath.EvalSymlinks(dirB)
	if err != nil {
		realDirB = dirB
	}
	realGotCwd, err := filepath.EvalSymlinks(gotGHCwd)
	if err != nil {
		realGotCwd = gotGHCwd
	}
	if realGotCwd != realDirB {
		t.Fatalf("TC-186-05 gh working directory = %q, want dirB %q", realGotCwd, realDirB)
	}

	ghEnv := tc186ReadText(t, ghEnvFile)
	if !strings.Contains(ghEnv, "PATH=") {
		t.Fatalf("TC-186-05 scrubbed env missing PATH:\n%s", ghEnv)
	}
	for _, secret := range []string{
		"ANTHROPIC_API_KEY",
		"secret-anthropic-186",
		"AGENT_BUILDER_TELEGRAM_BOT_TOKEN",
		"secret-telegram-186",
		"OPENAI_API_KEY",
		"secret-openai-186",
	} {
		if strings.Contains(ghEnv, secret) {
			t.Fatalf("TC-186-05 publisher leaked %q into subprocess env:\n%s", secret, ghEnv)
		}
	}
}

func TestPublishRejectsRefspecFlagsAndProtectedBranches_TC_186_06(t *testing.T) {
	// TC-186-06: invalid, option-flag, refspec-injected, and protected target
	// branches are rejected before invoking git or gh (zero shim invocations).
	shimDir := t.TempDir()
	shimLog := filepath.Join(t.TempDir(), "shim.log")

	gitShim := tc186WriteShim(t, shimDir, "git", fmt.Sprintf(`#!/bin/sh
set -eu
printf 'git %%s\n' "$*" >> %s
exit 0
`, tc186PubShellQuote(shimLog)))
	ghShim := tc186WriteShim(t, shimDir, "gh", fmt.Sprintf(`#!/bin/sh
set -eu
printf 'gh %%s\n' "$*" >> %s
if [ "$1" = "pr" ] && [ "$2" = "view" ]; then
	exit 1
fi
printf 'https://github.com/example/repo/pull/186\n'
`, tc186PubShellQuote(shimLog)))

	pub := publisher.NewGitHubCLI(publisher.GitHubCLIConfig{
		GitPath:  gitShim,
		GHPath:   ghShim,
		Worktree: t.TempDir(),
		Remote:   "origin",
	})

	invalidBranches := []string{
		"+HEAD:main",
		":main",
		"--mirror",
		"-u",
		"main",
		"master",
		"HEAD",
		"feat..bad",
		"feat/~1",
		"feat branch",
		"refs/heads/main",
		"refs/heads/master",
		"refs/heads/HEAD",
		"feat.lock",
		"feat@{0}",
	}

	for _, branch := range invalidBranches {
		_, err := pub.Publish(context.Background(), publisher.Request{Branch: branch})
		if err == nil {
			t.Fatalf("TC-186-06 Publish(%q) error = nil, want validation error", branch)
		}
		if !errors.Is(err, publisher.ErrInvalidBranch) {
			t.Fatalf("TC-186-06 Publish(%q) error = %v, want ErrInvalidBranch", branch, err)
		}
	}

	_, remoteErr := pub.Publish(context.Background(), publisher.Request{
		Branch: "task/186-fix",
		Remote: "--mirror",
	})
	if !errors.Is(remoteErr, publisher.ErrInvalidRemote) {
		t.Fatalf("TC-186-06 flag-shaped remote error = %v, want ErrInvalidRemote", remoteErr)
	}

	if _, statErr := os.Stat(shimLog); !os.IsNotExist(statErr) {
		t.Fatalf("TC-186-06 invalid inputs invoked git/gh shim: %q", tc186ReadText(t, shimLog))
	}

	res, err := pub.Publish(context.Background(), publisher.Request{Branch: "task/186-fix"})
	if err != nil {
		t.Fatalf("TC-186-06 valid branch Publish() error = %v, want nil", err)
	}
	if res.PRURL != "https://github.com/example/repo/pull/186" {
		t.Fatalf("TC-186-06 valid branch PRURL = %q, want pull/186", res.PRURL)
	}

	recorded := tc186ReadText(t, shimLog)
	if !strings.Contains(recorded, "git check-ref-format --branch task/186-fix") {
		t.Fatalf("TC-186-06 recorded log = %q, want git check-ref-format --branch", recorded)
	}
	if !strings.Contains(recorded, "git -c core.hooksPath=/dev/null push origin -- task/186-fix") {
		t.Fatalf("TC-186-06 recorded log = %q, want git -c core.hooksPath=/dev/null push origin -- task/186-fix", recorded)
	}
}

func TestPublishCreatesNewPRWhenExistingPRIsClosedOrMerged_TC_186_07(t *testing.T) {
	// TC-186-07: closed and merged PRs from gh pr view are ignored and trigger
	// gh pr create, whereas OPEN PRs are reused without calling gh pr create.
	for _, state := range []string{"CLOSED", "MERGED"} {
		t.Run("non_open_"+strings.ToLower(state), func(t *testing.T) {
			shimDir := t.TempDir()
			ghLog := filepath.Join(t.TempDir(), "gh.log")

			gitShim := tc186WriteShim(t, shimDir, "git", "#!/bin/sh\nexit 0\n")
			ghShim := tc186WriteShim(t, shimDir, "gh", fmt.Sprintf(`#!/bin/sh
set -eu
printf 'gh %%s\n' "$*" >> %s
if [ "$1" = "pr" ] && [ "$2" = "view" ]; then
	printf '{"url":"https://github.com/example/repo/pull/10","number":10,"state":"%s"}\n'
	exit 0
fi
if [ "$1" = "pr" ] && [ "$2" = "create" ]; then
	printf 'https://github.com/example/repo/pull/42\n'
	exit 0
fi
exit 1
`, tc186PubShellQuote(ghLog), state))

			pub := publisher.NewGitHubCLI(publisher.GitHubCLIConfig{
				GitPath:  gitShim,
				GHPath:   ghShim,
				Worktree: t.TempDir(),
				Remote:   "origin",
			})

			res, err := pub.Publish(context.Background(), publisher.Request{Branch: "task/186-reuse"})
			if err != nil {
				t.Fatalf("TC-186-07 (%s) Publish() error = %v, want nil", state, err)
			}
			if res.PRURL != "https://github.com/example/repo/pull/42" || res.PRID != "42" {
				t.Fatalf("TC-186-07 (%s) Result = %+v, want PRURL pull/42", state, res)
			}
			recorded := tc186ReadText(t, ghLog)
			if !strings.Contains(recorded, "gh pr create --head task/186-reuse --fill") {
				t.Fatalf("TC-186-07 (%s) gh log = %q, want gh pr create invoked", state, recorded)
			}
		})
	}

	t.Run("open_pr_reused_without_create", func(t *testing.T) {
		shimDir := t.TempDir()
		ghLog := filepath.Join(t.TempDir(), "gh.log")

		gitShim := tc186WriteShim(t, shimDir, "git", "#!/bin/sh\nexit 0\n")
		ghShim := tc186WriteShim(t, shimDir, "gh", fmt.Sprintf(`#!/bin/sh
set -eu
printf 'gh %%s\n' "$*" >> %s
if [ "$1" = "pr" ] && [ "$2" = "view" ]; then
	printf '{"url":"https://github.com/example/repo/pull/99","number":99,"state":"OPEN"}\n'
	exit 0
fi
exit 1
`, tc186PubShellQuote(ghLog)))

		pub := publisher.NewGitHubCLI(publisher.GitHubCLIConfig{
			GitPath:  gitShim,
			GHPath:   ghShim,
			Worktree: t.TempDir(),
			Remote:   "origin",
		})

		res, err := pub.Publish(context.Background(), publisher.Request{Branch: "task/186-open"})
		if err != nil {
			t.Fatalf("TC-186-07 (OPEN) Publish() error = %v, want nil", err)
		}
		if res.PRURL != "https://github.com/example/repo/pull/99" || res.PRID != "99" {
			t.Fatalf("TC-186-07 (OPEN) Result = %+v, want PRURL pull/99", res)
		}
		recorded := tc186ReadText(t, ghLog)
		if strings.Contains(recorded, "gh pr create") {
			t.Fatalf("TC-186-07 (OPEN) gh pr create should not run when OPEN PR exists: %q", recorded)
		}
	})
}

func tc186InitBranchCommit(t *testing.T, gitPath, repoDir, remoteURL, branch, fileName, contents string) {
	t.Helper()
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", repoDir, err)
	}
	tc186RunGit(t, repoDir, gitPath, "init")
	tc186RunGit(t, repoDir, gitPath, "remote", "add", "origin", remoteURL)
	tc186RunGit(t, repoDir, gitPath, "checkout", "-b", branch)
	if err := os.WriteFile(filepath.Join(repoDir, fileName), []byte(contents), 0o600); err != nil {
		t.Fatalf("write %s: %v", fileName, err)
	}
	tc186RunGit(t, repoDir, gitPath, "add", fileName)
	tc186RunGit(t, repoDir, gitPath,
		"-c", "user.name=Test",
		"-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false",
		"commit", "-m", "test commit")
}

func tc186RunGit(t *testing.T, dir, gitPath string, args ...string) string {
	t.Helper()
	cmd := exec.Command(gitPath, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %q failed: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func tc186RevParse(t *testing.T, gitPath, repoDir, rev string) string {
	t.Helper()
	return tc186RunGit(t, repoDir, gitPath, "rev-parse", rev)
}

func tc186RevParseBare(t *testing.T, gitPath, bareDir, rev string) string {
	t.Helper()
	return tc186RunGit(t, "", gitPath, "--git-dir="+bareDir, "rev-parse", rev)
}

func tc186WriteShim(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write shim %s: %v", name, err)
	}
	return path
}

func tc186ReadText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func tc186PubShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
