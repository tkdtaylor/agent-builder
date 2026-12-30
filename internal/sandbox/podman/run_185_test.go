package podman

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

	"github.com/tkdtaylor/agent-builder/internal/sandbox"
)

// TestTC185_04_PodmanRunnerResolvesRelativeLauncherFromExternalWorktree verifies
// that podman.NewWithLauncher (and podman.New) resolves a relative launcher path
// independent of req.Worktree, executing with cmd.Dir == req.Worktree and exit 0.
// TC-185-04 (REQ-185-02).
func TestTC185_04_PodmanRunnerResolvesRelativeLauncherFromExternalWorktree(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}

	launcherDir := t.TempDir()
	absLauncher := filepath.Join(launcherDir, "fake-rel-launcher.sh")
	script := "#!/bin/sh\npwd\n"
	if err := os.WriteFile(absLauncher, []byte(script), 0o755); err != nil {
		t.Fatalf("failed to write fake launcher: %v", err)
	}

	relLauncher, err := filepath.Rel(cwd, absLauncher)
	if err != nil {
		t.Fatalf("failed to compute relative launcher path: %v", err)
	}
	if filepath.IsAbs(relLauncher) {
		t.Fatalf("TC-185-04: expected relative launcher path, got %q", relLauncher)
	}

	externalWorktree := t.TempDir()
	runner := NewWithLauncher(relLauncher)
	res, exitCode, err := runner.Run(sandbox.Request{
		Command:  []string{"-c", "true"},
		Worktree: externalWorktree,
	})
	if err != nil {
		t.Fatalf("TC-185-04: Run() with relative launcher failed: %v", err)
	}
	if exitCode != 0 {
		t.Fatalf("TC-185-04: expected exit code 0, got %d (stderr=%q)", exitCode, res.Stderr)
	}

	wantWorktree, err := filepath.EvalSymlinks(externalWorktree)
	if err != nil {
		wantWorktree = externalWorktree
	}
	gotWorktree, err := filepath.EvalSymlinks(strings.TrimSpace(res.Stdout))
	if err != nil {
		gotWorktree = strings.TrimSpace(res.Stdout)
	}
	if gotWorktree != wantWorktree {
		t.Fatalf("TC-185-04: launcher ran in %q, want req.Worktree %q", gotWorktree, wantWorktree)
	}

	// Verify podman.New() also resolves the default relative repo launcher to an
	// existing absolute file path even when constructed from internal/sandbox/podman.
	defaultRunner := New()
	if !filepath.IsAbs(defaultRunner.launcherPath) {
		t.Fatalf("TC-185-04: expected New() launcherPath to be absolute, got %q", defaultRunner.launcherPath)
	}
	if _, statErr := os.Stat(defaultRunner.launcherPath); statErr != nil {
		t.Fatalf("TC-185-04: expected New() resolved launcher %q to exist: %v", defaultRunner.launcherPath, statErr)
	}
}

// TestTC185_05_PodmanRunnerWallClockTimeoutRaceCleanAndRunsExitTrap verifies
// that wall-clock timeout sends SIGTERM to the launcher process group without
// racing cmd.ProcessState, allows the launcher TERM/EXIT trap to write its
// cleanup marker, and terminates background child processes in the group.
// TC-185-05 (REQ-185-02).
func TestTC185_05_PodmanRunnerWallClockTimeoutRaceCleanAndRunsExitTrap(t *testing.T) {
	tempDir := t.TempDir()
	worktree := filepath.Join(tempDir, "work")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatalf("failed to create worktree: %v", err)
	}

	cleanupMarker := filepath.Join(tempDir, "cleanup.marker")
	childPIDFile := filepath.Join(tempDir, "child.pid")
	fakeLauncher := filepath.Join(tempDir, "trap-launcher.sh")
	script := `#!/usr/bin/env bash
trap 'echo cleaned > "$CleanupMarker"; exit 143' TERM EXIT
sleep 30 &
child_pid=$!
printf '%d\n' "$child_pid" > "$ChildPIDFile"
wait "$child_pid"
`
	if err := os.WriteFile(fakeLauncher, []byte(script), 0o755); err != nil {
		t.Fatalf("failed to write fake launcher: %v", err)
	}

	t.Setenv("CleanupMarker", cleanupMarker)
	t.Setenv("ChildPIDFile", childPIDFile)

	runner := NewWithLauncher(fakeLauncher)
	_, exitCode, err := runner.Run(sandbox.Request{
		Command:  []string{"-c", "sleep 30"},
		Worktree: worktree,
		Limits: sandbox.Limits{
			WallClockTimeout: 150 * time.Millisecond,
		},
	})
	if err == nil {
		t.Fatalf("TC-185-05: expected timeout error, got nil")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("TC-185-05: expected context.DeadlineExceeded, got %v", err)
	}
	if exitCode != -1 {
		t.Fatalf("TC-185-05: expected exit code -1, got %d", exitCode)
	}

	markerData, readErr := os.ReadFile(cleanupMarker)
	if readErr != nil {
		t.Fatalf("TC-185-05: expected cleanup trap to write %q: %v", cleanupMarker, readErr)
	}
	if strings.TrimSpace(string(markerData)) != "cleaned" {
		t.Fatalf("TC-185-05: cleanup marker = %q, want \"cleaned\"", string(markerData))
	}

	pidBytes, pidErr := os.ReadFile(childPIDFile)
	if pidErr != nil {
		t.Fatalf("TC-185-05: expected child PID file %q: %v", childPIDFile, pidErr)
	}
	childPID, parseErr := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if parseErr != nil {
		t.Fatalf("TC-185-05: invalid child PID %q: %v", string(pidBytes), parseErr)
	}
	waitForProcessGonePodman185(t, childPID)
}

// TestTC185_06_RunShHeadlessNonTTYAndCommaPathRejection verifies (a) run.sh
// omits -t and -it when stdin is not a TTY, and (b) run.sh fails closed before
// invoking podman when a bind-mount path contains a comma.
// TC-185-06 (REQ-185-03).
func TestTC185_06_RunShHeadlessNonTTYAndCommaPathRejection(t *testing.T) {
	runSh := New().launcherPath
	if _, err := os.Stat(runSh); err != nil {
		t.Fatalf("TC-185-06: run.sh not found at %q: %v", runSh, err)
	}

	t.Run("headless_non_tty_omits_tty_flag", func(t *testing.T) {
		tempDir := t.TempDir()
		stubDir := filepath.Join(tempDir, "bin")
		worktree := filepath.Join(tempDir, "work")
		gateTools := makeFakeGateTools185(t, filepath.Join(tempDir, "gate-tools"))
		allowlist := filepath.Join(tempDir, "empty.allowlist")
		argvFile := filepath.Join(tempDir, "podman-run-argv.txt")
		podmanCallsFile := filepath.Join(tempDir, "podman-calls.txt")

		if err := os.MkdirAll(stubDir, 0o755); err != nil {
			t.Fatalf("mkdir stubDir: %v", err)
		}
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatalf("mkdir worktree: %v", err)
		}
		if err := os.WriteFile(allowlist, nil, 0o600); err != nil {
			t.Fatalf("write empty allowlist: %v", err)
		}

		writeHeadlessPodmanStub185(t, stubDir, argvFile, podmanCallsFile)

		cmd := exec.Command(
			"bash", runSh,
			"--worktree", worktree,
			"--gate-tools", gateTools,
			"--egress-allowlist", allowlist,
			"--image", "stub-image:185",
			"--", "-c", "true",
		)
		cmd.Stdin = nil
		cmd.Env = append(
			os.Environ(),
			"PATH="+stubDir+":"+os.Getenv("PATH"),
			"EXEC_BOX_STORAGE_QUOTA_SUPPORTED=0",
			"EXEC_BOX_STORAGE_SIZE=",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("TC-185-06a: run.sh failed in headless mode: %v\noutput:\n%s", err, string(out))
		}

		argvBytes, err := os.ReadFile(argvFile)
		if err != nil {
			t.Fatalf("TC-185-06a: stub podman run argv not recorded: %v", err)
		}
		args := strings.Split(strings.TrimSpace(string(argvBytes)), "\n")
		foundInteractive := false
		for _, arg := range args {
			if arg == "-t" || arg == "-it" || arg == "-ti" || arg == "--tty" {
				t.Fatalf("TC-185-06a: forbidden TTY flag %q passed in headless podman run argv: %v", arg, args)
			}
			if arg == "-i" {
				foundInteractive = true
			}
		}
		if !foundInteractive {
			t.Fatalf("TC-185-06a: expected -i in headless podman run argv, got: %v", args)
		}
	})

	t.Run("comma_in_mount_path_rejected_before_podman", func(t *testing.T) {
		tempDir := t.TempDir()
		stubDir := filepath.Join(tempDir, "bin")
		commaWorktree := filepath.Join(tempDir, "tmp", "work,bad")
		gateTools := makeFakeGateTools185(t, filepath.Join(tempDir, "gate-tools"))
		allowlist := filepath.Join(tempDir, "empty.allowlist")
		argvFile := filepath.Join(tempDir, "podman-run-argv.txt")
		podmanCallsFile := filepath.Join(tempDir, "podman-calls.txt")

		if err := os.MkdirAll(stubDir, 0o755); err != nil {
			t.Fatalf("mkdir stubDir: %v", err)
		}
		if err := os.MkdirAll(commaWorktree, 0o755); err != nil {
			t.Fatalf("mkdir commaWorktree: %v", err)
		}
		if err := os.WriteFile(allowlist, nil, 0o600); err != nil {
			t.Fatalf("write allowlist: %v", err)
		}
		writeHeadlessPodmanStub185(t, stubDir, argvFile, podmanCallsFile)

		cmd := exec.Command(
			"bash", runSh,
			"--worktree", commaWorktree,
			"--gate-tools", gateTools,
			"--egress-allowlist", allowlist,
			"--", "-c", "true",
		)
		cmd.Stdin = nil
		cmd.Env = append(os.Environ(), "PATH="+stubDir+":"+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("TC-185-06b: expected run.sh to reject comma worktree path %q, but it exited 0", commaWorktree)
		}
		if !strings.Contains(string(out), "work,bad") {
			t.Fatalf("TC-185-06b: expected error output to name invalid path %q, got:\n%s", commaWorktree, string(out))
		}
		if _, statErr := os.Stat(podmanCallsFile); !os.IsNotExist(statErr) {
			t.Fatalf("TC-185-06b: podman was invoked despite invalid comma worktree path")
		}

		// Also verify comma rejection on --gate-tools before podman is invoked.
		cleanWorktree := filepath.Join(tempDir, "clean-work")
		commaGateTools := filepath.Join(tempDir, "tools,bad")
		if err := os.MkdirAll(cleanWorktree, 0o755); err != nil {
			t.Fatalf("mkdir cleanWorktree: %v", err)
		}
		if err := os.MkdirAll(commaGateTools, 0o755); err != nil {
			t.Fatalf("mkdir commaGateTools: %v", err)
		}
		cmdTools := exec.Command(
			"bash", runSh,
			"--worktree", cleanWorktree,
			"--gate-tools", commaGateTools,
			"--egress-allowlist", allowlist,
			"--", "-c", "true",
		)
		cmdTools.Stdin = nil
		cmdTools.Env = append(os.Environ(), "PATH="+stubDir+":"+os.Getenv("PATH"))
		outTools, errTools := cmdTools.CombinedOutput()
		if errTools == nil {
			t.Fatalf("TC-185-06b: expected run.sh to reject comma gate-tools path %q", commaGateTools)
		}
		if !strings.Contains(string(outTools), "tools,bad") {
			t.Fatalf("TC-185-06b: expected error output to name invalid gate-tools path, got:\n%s", string(outTools))
		}
		if _, statErr := os.Stat(podmanCallsFile); !os.IsNotExist(statErr) {
			t.Fatalf("TC-185-06b: podman was invoked despite invalid comma gate-tools path")
		}
	})
}

// TestTC185_07_EmptyEgressAllowlistEnforcesTotalDeny verifies (a) podman.Runner
// explicitly passes an empty --egress-allowlist file when EgressAllowlist is
// nil/empty (never falling back to containment/execution-box/egress.allowlist),
// and (b) egress-sidecar.sh and run.sh --print-egress-plan emit a default-drop
// ruleset with no invalid empty `elements = {  }` nftables block.
// TC-185-07 (REQ-185-03).
func TestTC185_07_EmptyEgressAllowlistEnforcesTotalDeny(t *testing.T) {
	t.Run("podman_runner_passes_explicit_empty_allowlist", func(t *testing.T) {
		tempDir := t.TempDir()
		worktree := filepath.Join(tempDir, "work")
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatalf("mkdir worktree: %v", err)
		}

		recordFile := filepath.Join(tempDir, "recorded-allowlist.txt")
		copiedAllowlist := filepath.Join(tempDir, "copied.allowlist")
		fakeLauncher := filepath.Join(tempDir, "fake-launcher.sh")
		script := fmt.Sprintf(`#!/bin/sh
set -eu
allowlist_arg=""
while [ "$#" -gt 0 ]; do
	case "$1" in
		--egress-allowlist)
			allowlist_arg="$2"
			shift 2
			;;
		--)
			shift
			break
			;;
		*)
			shift
			;;
	esac
done
if [ -z "$allowlist_arg" ]; then
	echo "MISSING_FLAG" > %q
	exit 1
fi
printf '%%s\n' "$allowlist_arg" > %q
cp "$allowlist_arg" %q
`, recordFile, recordFile, copiedAllowlist)
		if err := os.WriteFile(fakeLauncher, []byte(script), 0o755); err != nil {
			t.Fatalf("write fake launcher: %v", err)
		}

		runner := NewWithLauncher(fakeLauncher)
		_, exitCode, err := runner.Run(sandbox.Request{
			Command:  []string{"-c", "true"},
			Worktree: worktree,
			Limits:   sandbox.Limits{EgressAllowlist: nil},
		})
		if err != nil {
			t.Fatalf("TC-185-07a: Run() returned error: %v", err)
		}
		if exitCode != 0 {
			t.Fatalf("TC-185-07a: expected exit code 0, got %d", exitCode)
		}

		recordedPathBytes, err := os.ReadFile(recordFile)
		if err != nil {
			t.Fatalf("TC-185-07a: failed to read recorded allowlist path: %v", err)
		}
		recordedPath := strings.TrimSpace(string(recordedPathBytes))
		if recordedPath == "" || recordedPath == "MISSING_FLAG" {
			t.Fatalf("TC-185-07a: --egress-allowlist flag was omitted")
		}
		if strings.HasSuffix(recordedPath, "containment/execution-box/egress.allowlist") {
			t.Fatalf("TC-185-07a: unexpectedly fell back to repo default allowlist %q", recordedPath)
		}

		copiedBytes, err := os.ReadFile(copiedAllowlist)
		if err != nil {
			t.Fatalf("TC-185-07a: failed to read copied allowlist: %v", err)
		}
		if len(copiedBytes) != 0 {
			t.Fatalf("TC-185-07a: expected 0-byte explicit allowlist for nil EgressAllowlist, got %q", string(copiedBytes))
		}
	})

	t.Run("egress_sidecar_and_run_sh_empty_allowlist_ruleset", func(t *testing.T) {
		runSh := New().launcherPath
		sidecarSh := filepath.Join(filepath.Dir(runSh), "egress-sidecar.sh")
		if _, err := os.Stat(sidecarSh); err != nil {
			t.Fatalf("TC-185-07b: egress-sidecar.sh not found at %q: %v", sidecarSh, err)
		}

		tempDir := t.TempDir()
		stubDir := filepath.Join(tempDir, "bin")
		stateDir := filepath.Join(tempDir, "state")
		emptyAllowlist := filepath.Join(tempDir, "empty.resolved")
		rulesFile := filepath.Join(tempDir, "egress-empty.nft")
		nftInvocations := filepath.Join(tempDir, "nft-invocations.txt")

		if err := os.MkdirAll(stubDir, 0o755); err != nil {
			t.Fatalf("mkdir stubDir: %v", err)
		}
		if err := os.WriteFile(emptyAllowlist, nil, 0o600); err != nil {
			t.Fatalf("write emptyAllowlist: %v", err)
		}
		nftStub := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\nexit 0\n", nftInvocations)
		if err := os.WriteFile(filepath.Join(stubDir, "nft"), []byte(nftStub), 0o755); err != nil {
			t.Fatalf("write nft stub: %v", err)
		}

		sidecarCmd := exec.Command("sh", sidecarSh)
		sidecarCmd.Env = append(
			os.Environ(),
			"PATH="+stubDir+":"+os.Getenv("PATH"),
			"EXEC_BOX_RESOLVED_EGRESS_ALLOWLIST="+emptyAllowlist,
			"EXEC_BOX_EGRESS_STATE_DIR="+stateDir,
			"EXEC_BOX_EGRESS_RULES="+rulesFile,
			"EXEC_BOX_EGRESS_SIDECAR_TEST_EXIT=1",
		)
		out, err := sidecarCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("TC-185-07b: egress-sidecar.sh failed on empty allowlist: %v\noutput:\n%s", err, string(out))
		}

		rulesBytes, err := os.ReadFile(rulesFile)
		if err != nil {
			t.Fatalf("TC-185-07b: failed to read generated nftables ruleset: %v", err)
		}
		rules := string(rulesBytes)
		if strings.Contains(rules, "elements =") {
			t.Fatalf("TC-185-07b: empty allowlist emitted invalid elements block:\n%s", rules)
		}
		if !strings.Contains(rules, "policy drop;") {
			t.Fatalf("TC-185-07b: expected output chain default policy drop in ruleset:\n%s", rules)
		}
		if !strings.Contains(rules, "reject") {
			t.Fatalf("TC-185-07b: expected reject rule in ruleset:\n%s", rules)
		}
		if _, statErr := os.Stat(filepath.Join(stateDir, "ready")); statErr != nil {
			t.Fatalf("TC-185-07b: expected sidecar ready marker: %v", statErr)
		}

		// Verify run.sh --print-egress-plan also reports total egress deny on empty allowlist.
		planCmd := exec.Command("bash", runSh, "--egress-allowlist", emptyAllowlist, "--print-egress-plan")
		planOut, planErr := planCmd.CombinedOutput()
		if planErr != nil {
			t.Fatalf("TC-185-07b: run.sh --print-egress-plan failed on empty allowlist: %v\noutput:\n%s", planErr, string(planOut))
		}
		if !strings.Contains(string(planOut), "defaultAction=deny") || !strings.Contains(string(planOut), "empty allowlist; total egress deny") {
			t.Fatalf("TC-185-07b: unexpected --print-egress-plan output:\n%s", string(planOut))
		}

		// Regression check: non-empty resolved allowlist still emits allowed_tcp4 elements.
		populatedAllowlist := filepath.Join(tempDir, "populated.resolved")
		populatedRules := filepath.Join(tempDir, "egress-populated.nft")
		if err := os.WriteFile(populatedAllowlist, []byte("api.github.com 443 140.82.112.6\n"), 0o600); err != nil {
			t.Fatalf("write populatedAllowlist: %v", err)
		}
		popCmd := exec.Command("sh", sidecarSh)
		popCmd.Env = append(
			os.Environ(),
			"PATH="+stubDir+":"+os.Getenv("PATH"),
			"EXEC_BOX_RESOLVED_EGRESS_ALLOWLIST="+populatedAllowlist,
			"EXEC_BOX_EGRESS_STATE_DIR="+filepath.Join(tempDir, "state-pop"),
			"EXEC_BOX_EGRESS_RULES="+populatedRules,
			"EXEC_BOX_EGRESS_SIDECAR_TEST_EXIT=1",
		)
		if popOut, popErr := popCmd.CombinedOutput(); popErr != nil {
			t.Fatalf("TC-185-07b: egress-sidecar.sh failed on populated allowlist: %v\noutput:\n%s", popErr, string(popOut))
		}
		popRulesBytes, err := os.ReadFile(populatedRules)
		if err != nil {
			t.Fatalf("TC-185-07b: failed to read populated ruleset: %v", err)
		}
		if !strings.Contains(string(popRulesBytes), "elements = { 140.82.112.6 . 443 }") {
			t.Fatalf("TC-185-07b: expected allowed_tcp4 elements in populated ruleset:\n%s", string(popRulesBytes))
		}
	})
}

// TestTC185_08_PodmanRegressionContracts verifies CR/LF rejection across
// podman.Runner, run.sh, and egress-sidecar.sh.
// TC-185-08 (REQ-185-03, REQ-185-04).
func TestTC185_08_PodmanRegressionContracts(t *testing.T) {
	tempDir := t.TempDir()
	worktree := filepath.Join(tempDir, "work")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatalf("mkdir worktree: %v", err)
	}

	launcherCalled := filepath.Join(tempDir, "called")
	fakeLauncher := filepath.Join(tempDir, "fake.sh")
	if err := os.WriteFile(fakeLauncher, []byte("#!/bin/sh\ntouch "+launcherCalled+"\n"), 0o755); err != nil {
		t.Fatalf("write fake launcher: %v", err)
	}

	runner := NewWithLauncher(fakeLauncher)
	for _, injected := range []string{
		"api.github.com:443 # ok\nevil.com:80 # injected",
		"api.github.com:443 # ok\revil.com:80 # injected",
	} {
		_, _, err := runner.Run(sandbox.Request{
			Command:  []string{"-c", "true"},
			Worktree: worktree,
			Limits:   sandbox.Limits{EgressAllowlist: []string{injected}},
		})
		if err == nil {
			t.Fatalf("TC-185-08: expected podman.Runner to reject CR/LF allowlist entry %q", injected)
		}
	}
	if _, statErr := os.Stat(launcherCalled); !os.IsNotExist(statErr) {
		t.Fatalf("TC-185-08: launcher must not run when allowlist contains CR/LF")
	}

	// Verify run.sh rejects carriage returns in allowlist files before Podman runs.
	runSh := New().launcherPath
	crAllowlist := filepath.Join(tempDir, "cr.allowlist")
	if err := os.WriteFile(crAllowlist, []byte("api.github.com:443 # comment\r\n"), 0o600); err != nil {
		t.Fatalf("write crAllowlist: %v", err)
	}
	crCmd := exec.Command("bash", runSh, "--egress-allowlist", crAllowlist, "--print-egress-plan")
	if out, err := crCmd.CombinedOutput(); err == nil {
		t.Fatalf("TC-185-08: expected run.sh to reject CR in allowlist, got output:\n%s", string(out))
	}
}

func makeFakeGateTools185(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir gate-tools: %v", err)
	}
	for _, tool := range []string{"golangci-lint", "dep-scan", "code-scanner"} {
		toolPath := filepath.Join(dir, tool)
		if err := os.WriteFile(toolPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatalf("write fake gate tool %s: %v", tool, err)
		}
	}
	return dir
}

func writeHeadlessPodmanStub185(t *testing.T, stubDir, argvFile, callsFile string) {
	t.Helper()
	podmanScript := fmt.Sprintf(`#!/usr/bin/env bash
set -eu
printf '%%s\n' "$*" >> %q
sub="${1:-}"
shift || true
case "$sub" in
	info)
		if [ "${1:-}" = "--format" ]; then
			case "${2:-}" in
				'{{json .Host.OCIRuntimes}}')
					printf '{"runsc":"/usr/bin/runsc","runc":"/usr/bin/runc"}\n'
					;;
				*)
					printf 'true\n'
					;;
			esac
		else
			printf 'true\n'
		fi
		exit 0
		;;
	build|pod|rm|logs)
		exit 0
		;;
	run)
		if [ "${1:-}" = "-d" ]; then
			for arg in "$@"; do
				case "$arg" in
					type=bind,source=*,target=/egress-state,*)
						state_dir="${arg#type=bind,source=}"
						state_dir="${state_dir%%%%,target=*}"
						printf 'ready\n' > "$state_dir/ready"
						break
						;;
				esac
			done
			exit 0
		fi
		printf '%%s\n' "$@" > %q
		exit 0
		;;
	*)
		exit 0
		;;
esac
`, callsFile, argvFile)
	if err := os.WriteFile(filepath.Join(stubDir, "podman"), []byte(podmanScript), 0o755); err != nil {
		t.Fatalf("write stub podman: %v", err)
	}
	for _, rt := range []string{"runsc", "runc"} {
		if err := os.WriteFile(filepath.Join(stubDir, rt), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatalf("write stub %s: %v", rt, err)
		}
	}
	if os.Geteuid() == 0 {
		idStub := "#!/bin/sh\nprintf '1000\\n'\n"
		if err := os.WriteFile(filepath.Join(stubDir, "id"), []byte(idStub), 0o755); err != nil {
			t.Fatalf("write stub id: %v", err)
		}
	}
}

func waitForProcessGonePodman185(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("child process %d is still alive after launcher timeout teardown", pid)
}
