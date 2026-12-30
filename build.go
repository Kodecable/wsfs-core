/*usr/bin/env go run "$0" "$@"; exit $? #*/
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

type target struct {
	os   string
	arch string
}

var targets = []target{
	{"linux", "386"}, {"linux", "amd64"}, {"linux", "amd64v3"}, {"linux", "arm"}, {"linux", "arm64"},
	{"windows", "386"}, {"windows", "amd64"}, {"windows", "amd64v3"}, {"windows", "arm64"},
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		os.Exit(1)
	}
}

func run() error {
	clean := flag.Bool("c", false, "remove build/ and exit")
	platform := flag.String("o", "all", "target OS")
	arch := flag.String("a", "all", "target architecture")
	mode := flag.String("m", "debug", "build mode (debug, release)")
	tags := flag.String("t", "", "comma-separated additional build tags (e.g. noclient)")
	version := flag.String("v", "", "override version")

	flag.Usage = func() {
		out := flag.CommandLine.Output()
		usageFile := "./build.go"
		if runtime.GOOS == "windows" {
			usageFile = "go run build.go"
		}
		targetStrings := []string{}
		for _, target := range targets {
			targetStrings = append(targetStrings, target.os+"/"+target.arch)
		}

		fmt.Fprintln(out, "Usage: "+usageFile+" [OPTIONS]")
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Default targets:")
		fmt.Fprintln(out, "  "+strings.Join(targetStrings, ","))
		fmt.Fprintln(out, "Manual Linux targets (-o linux -a ARCH): armsf, armv5sf, mipssf, mipslesf")
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Options:")
		flag.PrintDefaults()
		fmt.Fprintln(out, "  -h, --help")
		fmt.Fprintln(out, "    \tshow this help and exit")
	}

	flag.Parse()
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", flag.Args())
	}

	// go run places the executable in a temporary directory.
	_, selfFile, _, ok := runtime.Caller(0)
	if !ok || !filepath.IsAbs(selfFile) {
		_, err1 := os.Stat("build.go")
		_, err2 := os.Stat("src/go.mod")
		if err1 == nil && err2 == nil {
			fmt.Fprintln(os.Stderr, "cannot locate build.go, assume working directory is repository root.")
		} else {
			return fmt.Errorf("cannot locate build.go: try remove '-trimpath'")
		}
	}
	if err := os.Chdir(filepath.Dir(selfFile)); err != nil {
		return fmt.Errorf("enter repository root: %w", err)
	}
	if _, err := os.Stat("src/go.mod"); err != nil {
		return fmt.Errorf("verify repository root: %w", err)
	}

	if *clean {
		return os.RemoveAll("build")
	}

	if *mode != "debug" && *mode != "release" {
		return fmt.Errorf("unknown mode %q", *mode)
	}

	var selected []target
	if *platform == "all" || *arch == "all" {
		for _, t := range targets {
			if (*platform == "all" || *platform == t.os) && (*arch == "all" || *arch == t.arch) {
				selected = append(selected, t)
			}
		}
		if len(selected) == 0 {
			return fmt.Errorf("unsupported target %s/%s", *platform, *arch)
		}
	} else {
		selected = append(selected, target{os: *platform, arch: *arch})
	}

	var args, ldflags []string
	if *version != "" {
		if strings.ContainsAny(*version, " \t\r\n") {
			return fmt.Errorf("invalid version %q", *version)
		}
		ldflags = append(ldflags, "-X", "wsfs-core/version.Version="+*version)
	} else {
		ldflags = append(ldflags, "-X", "wsfs-core/version.Version=")
	}

	var buildTags []string
	for _, tag := range strings.Split(*tags, ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			buildTags = append(buildTags, tag)
		}
	}
	if *mode == "release" {
		if err := prepareResources(); err != nil {
			return err
		}
		args = append(args, "-trimpath", "-overlay=../build/overlay.json")
		ldflags = append(ldflags, "-s", "-w")
		buildTags = append(buildTags, "release")
	} else {
		ldflags = append(ldflags, "-X", "wsfs-core/version.Build="+time.Now().UTC().Format("20060102150405"))
	}
	if len(buildTags) != 0 {
		slices.Sort(buildTags)
		args = append(args, "-tags="+strings.Join(slices.Compact(buildTags), ","))
	}
	args = append(args, "-ldflags", strings.Join(ldflags, " "))

	if err := os.MkdirAll("build/output", 0755); err != nil {
		return err
	}
	for _, t := range selected {
		if err := t.build(args, *mode == "release"); err != nil {
			return err
		}
	}

	return nil
}

func (t target) build(flags []string, release bool) error {
	name := "wsfs-" + t.os + "-" + t.arch
	if t.os == "windows" {
		name += ".exe"
	}

	arch := t.arch
	var go386, goamd64, goarm, goarm64, gomips, gomips64 string
	switch arch {
	case "386":
		go386 = "sse2"
	case "amd64":
		goamd64 = "v1"
	case "amd64v3":
		arch = "amd64"
		goamd64 = "v3"
	case "arm":
		goarm = "7"
	case "armsf":
		arch = "arm"
		goarm = "7,softfloat"
	case "armv5sf":
		arch = "arm"
		goarm = "5,softfloat"
	case "mipssf":
		arch = "mips"
		gomips = "softfloat"
	case "mipslesf":
		arch = "mipsle"
		gomips = "softfloat"
	case "arm64":
		goarm64 = "v8.0"
	}

	env := []string{
		"CGO_ENABLED=0",
		"GOFLAGS=",
		"GOEXPERIMENT=",
		"GOOS=" + t.os,
		"GOARCH=" + arch,
		"GO386=" + go386,
		"GOAMD64=" + goamd64,
		"GOARM=" + goarm,
		"GOARM64=" + goarm64,
		"GOMIPS=" + gomips,
		"GOMIPS64=" + gomips64,
	}

	args := append([]string{"build"}, flags...)
	args = append(args, "-o", "../build/output/"+name, ".")
	cmd := exec.Command("go", args...)
	cmd.Dir = "src"
	cmd.Env = append(cmd.Environ(), env...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr

	mode := "release"
	if !release {
		mode = "debug"
	}
	fmt.Println("building."+mode, name)
	return cmd.Run()
}

// Map only minified files over their original paths for go:embed.
func prepareResources() error {
	minify, err := exec.LookPath("minify")
	if err != nil {
		return fmt.Errorf("release builds require minify: %w", err)
	}
	const dist = "build/dist"

	if err := os.RemoveAll(dist); err != nil {
		return err
	}
	if err := os.MkdirAll(dist, 0755); err != nil {
		return err
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}

	fmt.Println("minifying", "src/internal/server/webui/resources")
	resources := filepath.Join(root, "src/internal/server/webui/resources")
	replace := make(map[string]string)
	err = fs.WalkDir(os.DirFS(resources), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || (filepath.Ext(path) != ".js" && filepath.Ext(path) != ".css") {
			return nil
		}
		src, dst := filepath.Join(resources, path), filepath.Join(root, dist, path)
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		cmd := exec.Command(minify, "-o", dst, src)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("minify %s: %w", path, err)
		}
		replace[src] = dst
		return nil
	})
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(map[string]any{"Replace": replace}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile("build/overlay.json", data, 0644)
}
