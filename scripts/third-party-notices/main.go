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
	packages           []string // folders of its packages that are linked in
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
	cmd := exec.Command("go", "list", "-deps", "-json=Dir,Standard,Module", pkg)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	seen := map[string]*module{}
	std := module{Path: "std"}
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p struct {
			Dir      string
			Standard bool
			Module   *module
		}
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if p.Standard {
			std.packages = append(std.packages, p.Dir)
		} else if m := p.Module; m != nil && !m.Main {
			if m.Replace != nil {
				m = m.Replace
			}
			if seen[m.Path] == nil {
				seen[m.Path] = m
			}
			seen[m.Path].packages = append(seen[m.Path].packages, p.Dir)
		}
	}
	var mods []module
	for _, path := range slices.Sorted(maps.Keys(seen)) {
		mods = append(mods, *seen[path])
	}
	env, err := exec.Command("go", "env", "GOROOT", "GOVERSION").Output()
	if err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	std.Dir, std.Version, _ = strings.Cut(strings.TrimSpace(string(env)), "\n")
	return append(mods, std), nil
}

// notices returns the paths in m's directory of the files whose names start with LICENSE,
// LICENCE or COPYING, then NOTICE and PATENTS, in any case. It looks at the root, which must
// have a license, and in each folder from there to a linked package: code copied in from
// another project has its own license there.
func (m module) notices() ([]string, error) {
	dirs := map[string]bool{".": true}
	for _, pkg := range m.packages {
		dir, err := filepath.Rel(m.Dir, pkg)
		if err != nil || !filepath.IsLocal(dir) {
			return nil, fmt.Errorf("package folder %s is not in %s", pkg, m.Dir)
		}
		for ; dir != "."; dir = filepath.Dir(dir) {
			dirs[dir] = true
		}
	}
	var files []string
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		entries, err := os.ReadDir(filepath.Join(m.Dir, dir))
		if err != nil {
			return nil, err
		}
		var licenses, notices []string
		for _, e := range entries {
			name := strings.ToLower(e.Name())
			switch {
			case !e.Type().IsRegular():
			case strings.HasPrefix(name, "license"), strings.HasPrefix(name, "licence"), strings.HasPrefix(name, "copying"):
				licenses = append(licenses, filepath.Join(dir, e.Name()))
			case strings.HasPrefix(name, "notice"), strings.HasPrefix(name, "patents"):
				notices = append(notices, filepath.Join(dir, e.Name()))
			}
		}
		if dir == "." && len(licenses) == 0 {
			return nil, fmt.Errorf("no license file in %s", m.Dir)
		}
		files = append(append(files, licenses...), notices...)
	}
	return files, nil
}

// write writes each module's path, version, source, licenses and notices, then
// each other part's title and license.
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
		files, err := m.notices()
		if err != nil {
			return fmt.Errorf("module %s %s: %w", m.Path, m.Version, err)
		}
		fmt.Fprintf(&b, "\n%s\n%s %s\nSource: https://pkg.go.dev/%s@%s\n", rule, m.Path, m.Version, m.Path, m.Version)
		for _, name := range files {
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
