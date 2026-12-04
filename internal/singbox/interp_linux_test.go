package singbox

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPatchRunningExecutable(t *testing.T) {
	body, err := os.ReadFile("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "sing-box")
	if err := os.WriteFile(bin, body, 0750); err != nil {
		t.Fatal(err)
	}
	off, interp := readInterp(bin)
	if interp == "" {
		t.Skip("sh is statically linked")
	}
	link := bin + "-link"
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	original := bin + "-original"
	if err := os.Link(bin, original); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, "-c", "echo ready; read -r line && echo \"$line\"")
	cmd.Args[0] = "sh"
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	lines := bufio.NewScanner(out)
	if !lines.Scan() || lines.Text() != "ready" {
		t.Fatal("shell did not start")
	}

	// Running this executable pins its inode and makes OpenFile(O_WRONLY)
	// return ETXTBSY. The process must retain its old interpreter.
	replacement := "/" + strings.Repeat("x", len(interp)-1)
	if patched, err := patchInterpreter(link, off, replacement); err != nil || !patched {
		t.Fatalf("patched=%v err=%v", patched, err)
	}
	if _, got := readInterp(original); got != interp {
		t.Fatalf("running interpreter = %q", got)
	}
	if _, err := io.WriteString(stdin, "alive\n"); err != nil {
		t.Fatal(err)
	}
	if !lines.Scan() || lines.Text() != "alive" {
		t.Fatal("running shell did not respond after repair")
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
