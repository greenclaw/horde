package repo

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// CheckedFileMax is the most bytes ReadCheckedFile reads.
const CheckedFileMax = 1 << 16

// ReadCheckedFile is the text of the file a command's flag (named in errors, e.g. "--value-file") names, with one
// trailing newline cut. The commands that take one (horde profile set, horde feedback) run outside the beck's sandbox,
// which hides credential files: only a regular file inside main with a single link is read, symlinks resolved, so a beck
// cannot copy a hidden file into horde's records. A relative path is read from the cwd, like every file argument.
// ponytail: a directory of the path swapped for a symlink between the check and the open is still followed; only the
// final component is held by O_NOFOLLOW. That needs a cheating coordinator, which the threat model excludes.
func ReadCheckedFile(main, path, flag string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(real, main+string(filepath.Separator)) {
		return "", fmt.Errorf("%s %s is outside the main checkout %s: write the value file under it, e.g. in .horde/", flag, path, main)
	}
	if secretPath(real[len(main)+1:]) {
		return "", fmt.Errorf("%s %s is a git or secret file (.git/, .env, credentials, gateway.env): never copied into horde's records", flag, path)
	}
	f, err := OpenChecked(real, path, flag)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, CheckedFileMax+1))
	if err != nil {
		return "", err
	}
	if len(data) > CheckedFileMax {
		return "", fmt.Errorf("%s %s is over 64 KiB", flag, path)
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"), nil
}

// secretPath reports a path (relative to the main checkout) under .git/ or named like a secrets file: inside the
// checkout the sandbox hides nothing, and the secret guard hooks do not see a file named as a flag value.
// ponytail: a fixed name list, not a content scan; widen it when another secret file name turns up.
func secretPath(rel string) bool {
	// lower case throughout: the default macOS volume is case-insensitive and EvalSymlinks keeps the typed case (.GIT/config)
	parts := strings.Split(strings.ToLower(rel), string(filepath.Separator))
	base := parts[len(parts)-1]
	return slices.Contains(parts, ".git") || base == ".env" || strings.HasPrefix(base, ".env.") ||
		strings.HasPrefix(base, "credentials") || base == "gateway.env"
}

// OpenChecked opens the checked path real (named path in errors) without following a final symlink swapped in after the
// check, and without waiting for a FIFO's writer, then holds the opened file to one regular file with one link.
func OpenChecked(real, path, flag string) (*os.File, error) {
	f, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %v", flag, path, err)
	}
	st, err := f.Stat()
	switch {
	case err != nil:
	case !st.Mode().IsRegular():
		err = fmt.Errorf("%s %s is not a regular file", flag, path)
	default:
		if s, ok := st.Sys().(*syscall.Stat_t); !ok || s.Nlink != 1 {
			err = fmt.Errorf("%s %s has more than one hard link: write a fresh file", flag, path)
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
