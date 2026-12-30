package gate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestGateScrubsSecretsBoundsOutputAndRejectsInvalidInputs_TC_186_03(t *testing.T) {
	// TC-186-03(a): ambient secrets are scrubbed from Gate subprocess environments.
	t.Run("scrubs_ambient_secrets_from_go_test_env", func(t *testing.T) {
		t.Setenv("ANTHROPIC_API_KEY", "secret-1")
		t.Setenv("AGENT_BUILDER_TELEGRAM_BOT_TOKEN", "secret-2")
		t.Setenv("GITHUB_TOKEN", "secret-3")

		fixtureDir := t.TempDir()
		envDumpPath := filepath.Join(fixtureDir, "observed_env.txt")
		writeFile(t, filepath.Join(fixtureDir, "go.mod"), "module example.com/envscrub186\n\ngo 1.26.3\n")
		testSrc := fmt.Sprintf(`package envscrub186

import (
	"os"
	"strings"
	"testing"
)

func TestDumpEnv(t *testing.T) {
	data := strings.Join(os.Environ(), "\n") + "\n"
	if err := os.WriteFile(%q, []byte(data), 0o600); err != nil {
		t.Fatalf("write env dump: %%v", err)
	}
	for _, entry := range os.Environ() {
		t.Log(entry)
	}
}
`, envDumpPath)
		writeFile(t, filepath.Join(fixtureDir, "env_test.go"), testSrc)

		result := GoTestStep{}.Run(fixtureDir)
		if !result.OK {
			t.Fatalf("TC-186-03(a) GoTestStep.Run().OK = false, want true; output:\n%s", result.Output)
		}

		observed := readFile(t, envDumpPath)
		if !strings.Contains(observed, "PATH=") {
			t.Fatalf("TC-186-03(a) observed env missing PATH: %q", observed)
		}
		for _, forbidden := range []string{
			"ANTHROPIC_API_KEY",
			"secret-1",
			"AGENT_BUILDER_TELEGRAM_BOT_TOKEN",
			"secret-2",
			"GITHUB_TOKEN",
			"secret-3",
		} {
			if strings.Contains(observed, forbidden) {
				t.Fatalf("TC-186-03(a) GoTestStep leaked %q into subprocess env:\n%s", forbidden, observed)
			}
			if strings.Contains(result.Output, forbidden) {
				t.Fatalf("TC-186-03(a) StepResult.Output leaked %q:\n%s", forbidden, result.Output)
			}
		}
	})

	// TC-186-03(b): 10 MiB step output is capped at MaxStepOutputBytes with a truncation marker.
	t.Run("bounds_10mib_step_output_with_truncation_marker", func(t *testing.T) {
		helperDir := t.TempDir()
		helperSrc := filepath.Join(helperDir, "main.go")
		writeFile(t, helperSrc, `package main

import (
	"bytes"
	"os"
)

func main() {
	chunk := bytes.Repeat([]byte("A"), 64*1024)
	for i := 0; i < 160; i++ {
		_, _ = os.Stdout.Write(chunk)
	}
	os.Exit(1)
}
`)
		binDir := t.TempDir()
		stubScanner := filepath.Join(binDir, "code-scanner")
		buildCmd := exec.Command("go", "build", "-o", stubScanner, helperSrc)
		if out, err := buildCmd.CombinedOutput(); err != nil {
			t.Fatalf("build 10MiB stub code-scanner: %v\n%s", err, out)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		worktree := t.TempDir()
		result := CodeScannerStep{}.Run(worktree)
		if result.OK {
			t.Fatal("TC-186-03(b) CodeScannerStep.Run().OK = true, want false on exit 1")
		}
		if len(result.Output) != MaxStepOutputBytes {
			t.Fatalf("TC-186-03(b) len(Output) = %d, want capped at MaxStepOutputBytes (%d)", len(result.Output), MaxStepOutputBytes)
		}
		if !strings.HasSuffix(result.Output, outputTruncationMarker) {
			t.Fatalf("TC-186-03(b) Output missing truncation suffix %q", outputTruncationMarker)
		}
	})

	// TC-186-03(c): zero-step gate.New() errors, and blank repoPath fails closed without running in host CWD.
	t.Run("rejects_zero_step_gate_and_blank_repo_path", func(t *testing.T) {
		g, err := New()
		if !errors.Is(err, ErrNoSteps) {
			t.Fatalf("TC-186-03(c) New() error = %v, want %v", err, ErrNoSteps)
		}
		if g != nil {
			t.Fatalf("TC-186-03(c) New() gate = %#v, want nil", g)
		}

		spy := &fakeStep{name: "spy", ok: true}
		validGate, err := New(spy)
		if err != nil {
			t.Fatalf("TC-186-03(c) New(spy) error = %v", err)
		}

		for _, blank := range []string{"", "   ", "\t\n"} {
			verdict := validGate.Verify(blank)
			if verdict.OK {
				t.Fatalf("TC-186-03(c) Verify(%q).OK = true, want false", blank)
			}
			if spy.ran {
				t.Fatalf("TC-186-03(c) Verify(%q) executed step instead of failing closed", blank)
			}
		}

		marker := filepath.Join(t.TempDir(), "cwd-invoked")
		binDir := t.TempDir()
		quotedMarker := "'" + strings.ReplaceAll(marker, "'", "'\"'\"'") + "'"
		stubGo := filepath.Join(binDir, "go")
		if err := os.WriteFile(stubGo, []byte("#!/bin/sh\npwd > "+quotedMarker+"\nexit 0\n"), 0o755); err != nil {
			t.Fatalf("write stub go: %v", err)
		}
		t.Setenv("PATH", binDir)

		directResult := GoBuildStep{}.Run("")
		if directResult.OK {
			t.Fatal("TC-186-03(c) GoBuildStep{}.Run(\"\").OK = true, want false")
		}
		if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
			t.Fatalf("TC-186-03(c) blank repoPath executed subprocess in host CWD (stat err = %v)", statErr)
		}
	})
}

func TestVerifyContextCancelsHungStepSubprocessGroup_TC_186_04(t *testing.T) {
	// TC-186-04: VerifyContext cancels hung step and kills its entire process
	// group (including grandchildren holding stdout open) within 2s.
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	helperDir := t.TempDir()
	helperSrc := filepath.Join(helperDir, "main.go")
	src := fmt.Sprintf(`package main

import (
	"os"
	"os/exec"
	"strconv"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--grandchild-sleep" {
		_ = os.WriteFile(%q, []byte(strconv.Itoa(os.Getpid())), 0o600)
		time.Sleep(30 * time.Second)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		os.Exit(1)
	}
	child := exec.Command(exe, "--grandchild-sleep")
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		os.Exit(1)
	}
	_ = child.Wait()
}
`, pidFile)
	writeFile(t, helperSrc, src)

	binDir := t.TempDir()
	stubGo := filepath.Join(binDir, "go")
	buildCmd := exec.Command("go", "build", "-o", stubGo, helperSrc)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build hung stub go: %v\n%s", err, out)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	g, err := New(GoTestStep{})
	if err != nil {
		t.Fatalf("TC-186-04 New(GoTestStep{}) error = %v", err)
	}

	worktree := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	verdict := g.VerifyContext(ctx, worktree)
	elapsed := time.Since(start)

	if verdict.OK {
		t.Fatal("TC-186-04 VerifyContext().OK = true, want false on context timeout")
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("TC-186-04 VerifyContext took %v, want < 2s", elapsed)
	}

	rawPID := strings.TrimSpace(readFile(t, pidFile))
	grandchildPID, err := strconv.Atoi(rawPID)
	if err != nil || grandchildPID <= 0 {
		t.Fatalf("TC-186-04 invalid grandchild PID %q: %v", rawPID, err)
	}

	deadline := time.Now().Add(500 * time.Millisecond)
	var probeErr error
	for {
		probeErr = syscall.Kill(grandchildPID, 0)
		if errors.Is(probeErr, syscall.ESRCH) || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !errors.Is(probeErr, syscall.ESRCH) {
		_ = syscall.Kill(grandchildPID, syscall.SIGKILL)
		t.Fatalf("TC-186-04 grandchild PID %d remained alive after VerifyContext cancellation (kill(0) err = %v)", grandchildPID, probeErr)
	}
}
