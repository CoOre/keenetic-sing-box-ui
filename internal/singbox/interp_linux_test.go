package singbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPatchRunningExecutable(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "sing-box")
	if err := os.WriteFile(bin, body, 0750); err != nil {
		t.Fatal(err)
	}
	off, interp := readInterp(bin)
	if interp == "" {
		t.Skip("sleep is statically linked")
	}
	link := bin + "-link"
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	// Running this executable pins its inode and makes OpenFile(O_WRONLY)
	// return ETXTBSY. The process must retain its old interpreter.
	proc := filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "exe")
	replacement := "/" + strings.Repeat("x", len(interp)-1)
	if patched, err := patchInterpreter(link, off, replacement); err != nil || !patched {
		t.Fatalf("patched=%v err=%v", patched, err)
	}
	if _, got := readInterp(proc); got != interp {
		t.Fatalf("running interpreter = %q", got)
	}
	if _, got := readInterp(link); got != replacement {
		t.Fatalf("installed interpreter = %q", got)
	}
	if target, err := os.Readlink(link); err != nil || target != bin {
		t.Fatalf("symlink=%q err=%v", target, err)
	}
	info, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0750 {
		t.Errorf("mode = %v", info.Mode())
	}
}
