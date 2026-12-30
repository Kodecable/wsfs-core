package version

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"text/tabwriter"
	"wsfs-core/internal/share/wsfsprotocol"
	"wsfs-core/version"

	"github.com/spf13/cobra"
)

var (
	all bool
)

const (
	readBuildInfoFailedMessage = "Unknown (Error: ReadBuildInfo() failed)"
)

func printDependencies(info *debug.BuildInfo, ok bool) {
	fmt.Printf("Build dependencies:\n")
	if !ok {
		fmt.Printf("  %s\n", readBuildInfoFailedMessage)
		return
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for _, dep := range info.Deps {
		if dep.Path == "wsfs-core" {
			continue
		}
		module := dep
		for module.Replace != nil {
			module = module.Replace
		}

		if dep.Replace != nil {
			fmt.Fprintf(w, "  %s\t%s\treplaced by\t%s\t%s\n",
				dep.Path, dep.Version, module.Path, module.Version)
		} else {
			fmt.Fprintf(w, "  %s\t%s\n", dep.Path, dep.Version)
		}
	}
	w.Flush()
}

func printSettings(info *debug.BuildInfo, ok bool) {
	fmt.Printf("Build settings:\n")
	if !ok {
		fmt.Printf("  %s\n", readBuildInfoFailedMessage)
		return
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for _, setting := range info.Settings {
		if setting.Key == "GOOS" || setting.Key == "GOARCH" {
			continue
		}
		fmt.Fprintf(w, "  %s\t%s\n", setting.Key, setting.Value)
	}
	w.Flush()
}

var VersionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print version information",
	Args:  cobra.NoArgs,
	RunE: func(_ *cobra.Command, _ []string) error {
		bi, ok := debug.ReadBuildInfo()
		goVersion := "Unknown (Error: ReadBuildInfo() failed)"
		if ok {
			goVersion, _ = strings.CutPrefix(bi.GoVersion, "go")
		}

		fmt.Printf("WSFS %s ", version.Version)
		if version.Debug {
			fmt.Print("debug")
		} else {
			fmt.Print("release")
		}
		fmt.Println()
		if version.Build != "" {
			fmt.Printf("Build    %s\n", version.Build)
		}
		fmt.Printf("Protocol %s\n", wsfsprotocol.WSSubprotocol)
		fmt.Printf("Target   %s/%s\n", runtime.GOOS, runtime.GOARCH)
		fmt.Printf("Go       %s\n", goVersion)

		if all {
			printDependencies(bi, ok)
			printSettings(bi, ok)
		}
		return nil
	},
}

func init() {
	VersionCmd.Flags().BoolVarP(&all, "all", "a", false, "more technical info")
}
