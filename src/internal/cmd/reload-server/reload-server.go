//go:build unix

package reloadserver

import (
	"fmt"
	"syscall"
	cmdexit "wsfs-core/internal/cmd/exit"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

var serverPid int32

var ReloadConfigCmd = &cobra.Command{
	Use:   "reload-server",
	Short: "Tell a server reload config",
	Args:  cobra.NoArgs,
	RunE: func(c *cobra.Command, _ []string) error {
		var err error

		err = unix.Kill(int(serverPid), syscall.SIGHUP)
		if err != nil {
			return cmdexit.New(2, fmt.Errorf("send signal failed: %w", err))
		}
		return nil
	},
}

func init() {
	ReloadConfigCmd.Flags().Int32VarP(&serverPid, "pid", "p", 0, "Server pid")
	ReloadConfigCmd.MarkFlagRequired("pid")
}
