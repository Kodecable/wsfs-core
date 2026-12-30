//go:build unix

package cmd

import reloadserver "wsfs-core/internal/cmd/reload-server"

func init() {
	rootCmd.AddCommand(reloadserver.ReloadConfigCmd)
}
