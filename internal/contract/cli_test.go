package contract_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"mapguard/internal/fixture"
)

// TestCLIIndexScenarios measures the real command in a separate process. It is
// the only honest way to report what a user waits for: snapshot loading,
// integrity verification, normalization, comparison and index I/O.
//
// Wall-clock numbers move with machine load, so this test reports the best of
// several runs and the exit code it observed rather than asserting a latency.
func TestCLIIndexScenarios(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the CLI against a 200,000-parameter catalogue")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "mapguard")
	if err := compileCLI(t, bin); err != nil {
		t.Fatalf("compile: %v", err)
	}

	const maps, actions, params = 2500, 10, 8
	base := filepath.Join(root, "base")
	if err := fixture.Write(base, "cap-base", maps, actions, params, 0); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(root, "index")

	timed := func(withIndex bool, cand string) (time.Duration, int) {
		args := []string{"check", "--base", base, "--candidate", cand}
		if withIndex {
			args = append(args, "--index", index)
		}
		best := time.Duration(1 << 62)
		code := -1
		for i := 0; i < 3; i++ {
			start := time.Now()
			cmd := exec.Command(bin, args...)
			_, _ = cmd.CombinedOutput()
			if d := time.Since(start); d < best {
				best = d
			}
			code = cmd.ProcessState.ExitCode()
		}
		return best, code
	}

	scenarios := []struct {
		name    string
		changed int
	}{
		{"identical", 0},
		{"1 map changed", 1},
		{"1% changed (25 maps)", 25},
		{"10% changed (250 maps)", 250},
		{"100% changed (2500 maps)", 2500},
	}

	t.Log("mapguard check, 2,500 maps / 25,000 actions / 200,000 parameters")
	t.Logf("%-26s %10s %10s %10s %6s", "scenario", "no index", "index (1st)", "index (warm)", "exit")

	for _, sc := range scenarios {
		cand := filepath.Join(root, fmt.Sprintf("cand-%d", sc.changed))
		if err := fixture.Write(cand, fmt.Sprintf("cap-%d", sc.changed), maps, actions, params, sc.changed); err != nil {
			t.Fatal(err)
		}
		plain, plainCode := timed(false, cand)
		first, firstCode := timed(true, cand)
		warm, warmCode := timed(true, cand)
		if plainCode != firstCode || plainCode != warmCode {
			t.Fatalf("%s: exit codes disagree: no-index=%d first=%d warm=%d",
				sc.name, plainCode, firstCode, warmCode)
		}
		t.Logf("%-26s %10s %10s %10s %6d",
			sc.name, plain.Round(time.Millisecond), first.Round(time.Millisecond),
			warm.Round(time.Millisecond), plainCode)
	}

	if files, _ := filepath.Glob(filepath.Join(index, "*.idx")); len(files) > 0 {
		if st, err := os.Stat(files[0]); err == nil {
			t.Logf("index: %s, %.2f MiB", filepath.Base(files[0]), float64(st.Size())/(1<<20))
		}
	}
}

// TestCLIChurnInterleaved isolates the one case that must not regress. It
// alternates the two modes so machine load affects both equally, and reports
// the best of several runs rather than the worst.
func TestCLIChurnInterleaved(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the CLI against a 200,000-parameter catalogue")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "mapguard")
	if err := compileCLI(t, bin); err != nil {
		t.Fatalf("compile: %v", err)
	}
	const maps, actions, params = 2500, 10, 8
	base := filepath.Join(root, "base")
	all := filepath.Join(root, "all")
	if err := fixture.Write(base, "cap-base", maps, actions, params, 0); err != nil {
		t.Fatal(err)
	}
	if err := fixture.Write(all, "cap-all", maps, actions, params, maps); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(root, "index")
	// Seed the index so a run that wrongly used it would have something to hit.
	seed := filepath.Join(root, "seed")
	if err := fixture.Write(seed, "cap-seed", maps, actions, params, 0); err != nil {
		t.Fatal(err)
	}
	_ = exec.Command(bin, "check", "--base", base, "--candidate", seed, "--index", index).Run()

	once := func(useIndex bool) time.Duration {
		args := []string{"check", "--base", base, "--candidate", all}
		if useIndex {
			args = append(args, "--index", index)
		}
		start := time.Now()
		cmd := exec.Command(bin, args...)
		_, _ = cmd.CombinedOutput()
		return time.Since(start)
	}

	plain, indexed := time.Duration(1<<62), time.Duration(1<<62)
	for i := 0; i < 6; i++ {
		if d := once(false); d < plain {
			plain = d
		}
		if d := once(true); d < indexed {
			indexed = d
		}
	}
	load, _ := os.ReadFile("/proc/loadavg")
	t.Logf("load during run: %s", string(load))
	t.Logf("100%% churn, 2,500 maps changed")
	t.Logf("  no index   %s", plain.Round(time.Millisecond))
	t.Logf("  with index %s", indexed.Round(time.Millisecond))

	// The gate exists so an unusable index costs nothing. A few percent is
	// noise; a large gap means the gate is not doing its job.
	limit := plain + plain/4
	if indexed > limit {
		t.Fatalf("indexed churn is %s, more than 25%% above %s: the index is being used where it cannot help",
			indexed.Round(time.Millisecond), plain.Round(time.Millisecond))
	}
}

// compileCLI builds the command under test once.
func compileCLI(t *testing.T, out string) error {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", out, "./cmd/mapguard")
	cmd.Dir = repoDir(t)
	blob, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, blob)
	}
	return nil
}

func repoDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(filepath.Dir(dir))
}
