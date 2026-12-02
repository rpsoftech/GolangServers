package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

// resolveSecret returns a secret given on the command line in one of three
// ways: --NAME VALUE (visible to every user in the process list, so it prints a
// warning), --NAME-file FILE or --NAME-stdin. At most one may be used.
func resolveSecret(name, value, file string, stdinFlag bool, stdin io.Reader, warn io.Writer) (string, error) {
	n := 0
	for _, used := range []bool{value != "", file != "", stdinFlag} {
		if used {
			n++
		}
	}
	if n > 1 {
		return "", fmt.Errorf("use only one of --%s, --%s-file and --%s-stdin", name, name, name)
	}
	switch {
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("--%s-file: %w", name, err)
		}
		if st, err := os.Stat(file); err == nil && st.Mode().Perm()&0o077 != 0 && warn != nil && runtime.GOOS != "windows" {
			fmt.Fprintf(warn, "warning: %s is readable by other users; run chmod 600 %s\n", file, file)
		}
		return nonEmptySecret(name, string(b))
	case stdinFlag:
		b, err := io.ReadAll(io.LimitReader(stdin, 1<<16))
		if err != nil {
			return "", fmt.Errorf("--%s-stdin: %w", name, err)
		}
		return nonEmptySecret(name, string(b))
	case value != "":
		if warn != nil {
			fmt.Fprintf(warn, "warning: --%s puts the secret in the process list where other users can read it (ps). Use --%s-file FILE (mode 0600) or --%s-stdin instead.\n", name, name, name)
		}
		return value, nil
	}
	return "", nil
}

func nonEmptySecret(name, raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("the " + name + " is empty")
	}
	return s, nil
}
