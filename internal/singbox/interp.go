package singbox

import (
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Upstream linux builds of sing-box are dynamically linked against glibc
// (interpreter /lib/ld-linux-aarch64.so.1). KeeneticOS 5 firmware is
// musl-based and has no such loader, so the binary fails to start with
// "not found". Entware ships the same glibc loader under /opt/lib, and
// "/lib/" and "/opt/" have the same length: the interpreter path is
// rewritten in place to /opt/<loader>, a symlink to /opt/lib/<loader>. The
// process keeps its name, and every way of starting it keeps working.

// AdaptInterpreter makes bin runnable on firmware without its glibc loader
// and reports whether it patched the binary. It is a no-op for static
// binaries, when the system has the loader, and for Entware builds (their
// interpreter is already under /opt).
func AdaptInterpreter(bin string) (bool, error) {
	return adaptInterpreter("/", bin)
}

func adaptInterpreter(root, bin string) (bool, error) {
	off, interp := readInterp(bin)
	name, ok := strings.CutPrefix(interp, "/lib/")
	if !ok || name == "" || strings.Contains(name, "/") {
		return false, nil
	}
	if _, err := os.Stat(filepath.Join(root, "lib", name)); err == nil {
		return false, nil
	}
	if _, err := os.Stat(filepath.Join(root, "opt", "lib", name)); err != nil {
		return false, fmt.Errorf("%s needs %s: the firmware has none and Entware has no /opt/lib/%s", bin, interp, name)
	}
	if err := ensureSymlink(filepath.Join(root, "opt", name), "lib/"+name); err != nil {
		return false, err
	}
	return patchInterpreter(bin, off, "/opt/"+name)
}

func patchInterpreter(bin string, off int64, interp string) (bool, error) {
	// Keep the low-space path for new installs. Linux refuses to open a
	// running executable for writing even when its loader has disappeared.
	f, err := os.OpenFile(bin, os.O_WRONLY, 0)
	if errors.Is(err, syscall.ETXTBSY) {
		err = replaceBusyExecutable(bin, off, interp)
		return err == nil, err
	}
	if err != nil {
		return false, err
	}
	if _, err := f.WriteAt([]byte(interp), off); err != nil {
		f.Close()
		return false, err
	}
	err = f.Close()
	return err == nil, err
}

func replaceBusyExecutable(bin string, off int64, interp string) error {
	// Replace the target of an Entware symlink, preserving the link itself.
	dest, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return err
	}
	src, err := os.Open(dest)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".sing-box-interp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	// Close the writable fd before publishing the replacement, otherwise
	// the next exec could itself receive ETXTBSY.
	if _, err = io.Copy(tmp, src); err == nil {
		_, err = tmp.WriteAt([]byte(interp), off)
	}
	if err == nil {
		err = tmp.Chmod(info.Mode().Perm())
	}
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	current, err := os.Stat(dest)
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("%s changed during interpreter repair", dest)
	}
	return os.Rename(tmp.Name(), dest)
}

// readInterp returns the file offset and value of the ELF PT_INTERP path,
// or "" for anything that is not a dynamically linked ELF.
func readInterp(bin string) (int64, string) {
	f, err := elf.Open(bin)
	if err != nil {
		return 0, ""
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type != elf.PT_INTERP {
			continue
		}
		buf := make([]byte, p.Filesz)
		if _, err := p.ReadAt(buf, 0); err != nil {
			return 0, ""
		}
		return int64(p.Off), strings.TrimRight(string(buf), "\x00")
	}
	return 0, ""
}

func ensureSymlink(link, target string) error {
	if cur, err := os.Readlink(link); err == nil && cur == target {
		return nil
	}
	_ = os.Remove(link)
	return os.Symlink(target, link)
}
