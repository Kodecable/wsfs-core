// Run with:
//
//	go run ./tools/scan_x_sys_unix.go
//
// Set X_SYS_UNIX_DIR to scan a different golang.org/x/sys/unix checkout.
package main

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

// Scan targets begin. Adjust these lists to change the reported API surface.
var constantFamilies = map[string][]string{
	"open": {
		"O_RDONLY", "O_WRONLY", "O_RDWR", "O_TRUNC", "O_EXCL", "O_CREAT",
		"O_DIRECTORY", "O_APPEND", "O_NONBLOCK", "O_DSYNC", "O_SYNC", "O_DIRECT",
		"O_LARGEFILE", "O_NOFOLLOW", "O_NOATIME", "O_CLOEXEC", "O_PATH", "O_TMPFILE",
		"O_NOCTTY", "O_ASYNC",
	},
	"seek":    {"SEEK_SET", "SEEK_CUR", "SEEK_END", "SEEK_DATA", "SEEK_HOLE"},
	"lock":    {"F_RDLCK", "F_UNLCK", "F_WRLCK"},
	"ofdlock": {"F_OFD_SETLK", "F_OFD_SETLKW", "F_OFD_GETLK"},
	"rename":  {"RENAME_NOREPLACE", "RENAME_EXCHANGE", "RENAME_WHITEOUT"},
	"falloc": {
		"FALLOC_FL_KEEP_SIZE", "FALLOC_FL_PUNCH_HOLE", "FALLOC_FL_COLLAPSE_RANGE",
		"FALLOC_FL_ZERO_RANGE", "FALLOC_FL_INSERT_RANGE", "FALLOC_FL_UNSHARE_RANGE",
	},
}

var functionNames = []string{
	"CopyFileRange",
	"Fallocate",
	"Renameat2",
}

// Scan targets end.

type target struct {
	name   string
	goos   string
	goarch string
}

type targetScan struct {
	constants map[string]struct{}
	functions map[string]map[string]struct{}
}

func main() {
	base, err := unixDirectory()
	if err != nil {
		fatal(err)
	}
	fmt.Printf("BASE: %s\n", base)

	targets, err := discoverTargets(base)
	if err != nil {
		fatal(err)
	}
	scans, err := scanTargets(base, targets)
	if err != nil {
		fatal(err)
	}

	printConstantReport(targets, scans)
	printFunctionReport(targets, scans)
}

func unixDirectory() (string, error) {
	if base := os.Getenv("X_SYS_UNIX_DIR"); base != "" {
		return base, nil
	}

	gopath := os.Getenv("GOPATH")
	if gopath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("locate default GOPATH: %w", err)
		}
		gopath = filepath.Join(home, "go")
	}
	paths := filepath.SplitList(gopath)
	if len(paths) == 0 || paths[0] == "" {
		return "", fmt.Errorf("determine GOPATH from %q", gopath)
	}
	return filepath.Join(paths[0], "pkg", "mod", "golang.org", "x", "sys@v0.45.0", "unix"), nil
}

func discoverTargets(base string) ([]target, error) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", base, err)
	}

	var targets []target
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "zerrors_") || !strings.HasSuffix(name, ".go") {
			continue
		}
		name = strings.TrimSuffix(strings.TrimPrefix(name, "zerrors_"), ".go")
		goos, goarch, _ := strings.Cut(name, "_")
		targets = append(targets, target{name: name, goos: goos, goarch: goarch})
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("no zerrors_*.go files found in %s", base)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].name < targets[j].name })
	return targets, nil
}

func scanTargets(base string, targets []target) (map[string]targetScan, error) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", base, err)
	}
	var sourceNames []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			sourceNames = append(sourceNames, name)
		}
	}

	scans := make(map[string]targetScan, len(targets))
	for _, current := range targets {
		scan := targetScan{
			constants: make(map[string]struct{}),
			functions: make(map[string]map[string]struct{}),
		}
		for _, name := range sourceNames {
			matched, err := matchesTarget(base, name, current, targets)
			if err != nil {
				return nil, fmt.Errorf("match %s for %s: %w", name, current.name, err)
			}
			if !matched {
				continue
			}
			if err := collectDeclarations(filepath.Join(base, name), name, &scan); err != nil {
				return nil, err
			}
		}
		scans[current.name] = scan
	}
	return scans, nil
}

func matchesTarget(dir, name string, current target, targets []target) (bool, error) {
	if current.goarch != "" {
		context := buildContext(current.goos, current.goarch)
		return context.MatchFile(dir, name)
	}

	// A zerrors file without an architecture suffix represents declarations
	// shared by that OS. Keep only sources selected for every concrete target.
	matchedAny := false
	for _, candidate := range targets {
		if candidate.goos != current.goos || candidate.goarch == "" {
			continue
		}
		context := buildContext(candidate.goos, candidate.goarch)
		matched, err := context.MatchFile(dir, name)
		if err != nil || !matched {
			return false, err
		}
		matchedAny = true
	}
	return matchedAny, nil
}

func buildContext(goos, goarch string) build.Context {
	context := build.Default
	context.GOOS = goos
	context.GOARCH = goarch
	context.Compiler = "gc"
	context.CgoEnabled = false
	return context
}

func collectDeclarations(path, sourceName string, scan *targetScan) error {
	fileSet := token.NewFileSet()
	file, err := parser.ParseFile(fileSet, path, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	for _, declaration := range file.Decls {
		switch declaration := declaration.(type) {
		case *ast.FuncDecl:
			addFunction(scan, declaration.Name.Name, sourceName)
		case *ast.GenDecl:
			if declaration.Tok != token.CONST {
				continue
			}
			for _, spec := range declaration.Specs {
				valueSpec, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range valueSpec.Names {
					scan.constants[name.Name] = struct{}{}
				}
			}
		}
	}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if name, ok := syscallDirectiveName(comment.Text); ok {
				addFunction(scan, name, sourceName)
			}
		}
	}
	return nil
}

func syscallDirectiveName(comment string) (string, bool) {
	var rest string
	switch {
	case strings.HasPrefix(comment, "//sysnb ") || strings.HasPrefix(comment, "//sysnb\t"):
		rest = comment[len("//sysnb"):]
	case strings.HasPrefix(comment, "//sys ") || strings.HasPrefix(comment, "//sys\t"):
		rest = comment[len("//sys"):]
	default:
		return "", false
	}

	rest = strings.TrimLeft(rest, " \t")
	if rest == "" {
		return "", false
	}
	for index, runeValue := range rest {
		if index == 0 {
			if runeValue != '_' && !unicode.IsLetter(runeValue) {
				return "", false
			}
			continue
		}
		if runeValue != '_' && !unicode.IsLetter(runeValue) && !unicode.IsDigit(runeValue) {
			return rest[:index], true
		}
	}
	return rest, true
}

func addFunction(scan *targetScan, name, sourceName string) {
	if scan.functions[name] == nil {
		scan.functions[name] = make(map[string]struct{})
	}
	scan.functions[name][sourceName] = struct{}{}
}

func printConstantReport(targets []target, scans map[string]targetScan) {
	families := make([]string, 0, len(constantFamilies))
	for family := range constantFamilies {
		families = append(families, family)
	}
	sort.Strings(families)
	for _, family := range families {
		names := constantFamilies[family]
		groups := make(map[string][]string)
		for _, current := range targets {
			present := presentConstants(scans[current.name].constants, names)
			if len(present) != 0 {
				groups[strings.Join(present, "\x00")] = append(groups[strings.Join(present, "\x00")], current.name)
			}
		}

		keys := make([]string, 0, len(groups))
		for key := range groups {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(i, j int) bool {
			left, right := strings.Split(keys[i], "\x00"), strings.Split(keys[j], "\x00")
			if len(left) != len(right) {
				return len(left) < len(right)
			}
			return groups[keys[i]][0] < groups[keys[j]][0]
		})

		fmt.Printf("## %s\n", family)
		for index, key := range keys {
			present := strings.Split(key, "\x00")
			group := groups[key]
			fmt.Printf("GROUP %d: %d targets\n", index+1, len(group))
			fmt.Printf("  %s\n", strings.Join(present, ", "))
			fmt.Printf("  sample: %s\n", strings.Join(group, ", "))
		}
		fmt.Println()
	}
}

func presentConstants(constants map[string]struct{}, names []string) []string {
	var present []string
	for _, name := range names {
		if _, ok := constants[name]; ok {
			present = append(present, name)
		}
	}
	return present
}

func printFunctionReport(targets []target, scans map[string]targetScan) {
	for _, name := range functionNames {
		var present, missing []string
		for _, current := range targets {
			if _, ok := scans[current.name].functions[name]; ok {
				present = append(present, current.name)
			} else {
				missing = append(missing, current.name)
			}
		}

		fmt.Printf("## func %s\n", name)
		fmt.Printf("PRESENT: %d targets\n", len(present))
		for _, targetName := range present {
			fmt.Printf("  %s: %s\n", targetName, strings.Join(sortedKeys(scans[targetName].functions[name]), ", "))
		}
		fmt.Printf("MISSING: %d targets\n", len(missing))
		if len(missing) != 0 {
			fmt.Printf("  %s\n", strings.Join(missing, ", "))
		}
		fmt.Println()
	}
}

func sortedKeys(values map[string]struct{}) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "scan_x_sys_unix:", err)
	os.Exit(1)
}
