// Command third-party-notices writes the license and NOTICE texts of every
// module built into a main package, then each other title and license file
// given, for the THIRD_PARTY_NOTICES file of the QPKG:
//
//	go run ./scripts/third-party-notices ./cmd/open-s3-for-q [<title> <license file>]... > THIRD_PARTY_NOTICES
//
// It fails, and writes nothing, when a module has no license file.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// other is a third-party part that is not a Go module, such as an embedded font.
type other struct{ Title, File string }

type module struct {
	Path, Version, Dir string
	Main               bool
	Replace            *module
}

func main() {
	if len(os.Args) < 2 || len(os.Args)%2 != 0 {
		fmt.Fprintln(os.Stderr, "usage: third-party-notices <main package> [<title> <license file>]...")
		os.Exit(2)
	}
	var others []other
	for i := 2; i < len(os.Args); i += 2 {
		others = append(others, other{os.Args[i], os.Args[i+1]})
	}
	mods, err := buildList(os.Args[1])
	if err == nil {
		err = write(os.Stdout, mods, others)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "third-party-notices:", err)
		os.Exit(1)
	}
}

// buildList returns the modules of the packages linked into pkg, sorted by
// path, without our own module, followed by Go's standard library and runtime
// (BSD-3, so its license ships with the binary too) from the GOROOT that builds it.
func buildList(pkg string) ([]module, error) {
	cmd := exec.Command("go", "list", "-deps", "-json=Module", pkg)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	seen := map[string]module{}
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p struct{ Module *module }
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if m := p.Module; m != nil && !m.Main {
			if m.Replace != nil {
				m = m.Replace
			}
			seen[m.Path] = *m
		}
	}
	mods := slices.SortedFunc(maps.Values(seen), func(a, b module) int { return strings.Compare(a.Path, b.Path) })
	env, err := exec.Command("go", "env", "GOROOT", "GOVERSION").Output()
	if err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	goroot, version, _ := strings.Cut(strings.TrimSpace(string(env)), "\n")
	return append(mods, module{Path: "std", Version: version, Dir: goroot}), nil
}

// write writes each module's path, version, source and the files at the root
// of its directory whose names start with LICENSE, LICENCE or COPYING, then
// NOTICE and PATENTS, in any case; then each other part's title and license.
func write(w io.Writer, mods []module, others []other) error {
	var b bytes.Buffer
	b.WriteString("Third-party software in Open S3 for Q\n\n" +
		"Open S3 for Q is built with the Go modules below. Each entry gives the module's path and\n" +
		"version, where its source is, and the license and NOTICE files of that version. The\n" +
		"other third-party parts it embeds follow the modules, each with its license.\n")
	rule := strings.Repeat("=", 80)
	file := func(name string, text []byte) {
		fmt.Fprintf(&b, "\n---- %s ----\n\n%s", name, text)
		if !bytes.HasSuffix(text, []byte("\n")) {
			b.WriteByte('\n')
		}
	}
	for _, m := range mods {
		entries, err := os.ReadDir(m.Dir)
		if err != nil {
			return fmt.Errorf("module %s %s: %w", m.Path, m.Version, err)
		}
		var licenses, notices []string
		for _, e := range entries {
			name := strings.ToLower(e.Name())
			switch {
			case !e.Type().IsRegular():
			case strings.HasPrefix(name, "license"), strings.HasPrefix(name, "licence"), strings.HasPrefix(name, "copying"):
				licenses = append(licenses, e.Name())
			case strings.HasPrefix(name, "notice"), strings.HasPrefix(name, "patents"):
				notices = append(notices, e.Name())
			}
		}
		if len(licenses) == 0 {
			return fmt.Errorf("module %s %s has no license file in %s", m.Path, m.Version, m.Dir)
		}
		fmt.Fprintf(&b, "\n%s\n%s %s\nSource: https://pkg.go.dev/%s@%s\n", rule, m.Path, m.Version, m.Path, m.Version)
		for _, name := range append(licenses, notices...) {
			text, err := os.ReadFile(filepath.Join(m.Dir, name))
			if err != nil {
				return err
			}
			file(name, text)
		}
	}
	for _, o := range others {
		text, err := os.ReadFile(o.File)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "\n%s\n%s\n", rule, o.Title)
		file(filepath.Base(o.File), text)
	}
	_, err := w.Write(b.Bytes())
	return err
}
