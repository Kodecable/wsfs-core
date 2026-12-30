//go:build (unix || windows) && !noclient

package cmd

import "wsfs-core/internal/cmd/mount"

func init() {
	rootCmd.Short = "Mount or serve a Websocket Filesystem"
	rootCmd.AddCommand(mount.MountCmd)
}
